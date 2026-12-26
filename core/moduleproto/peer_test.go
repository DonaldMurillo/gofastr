package moduleproto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func newPeerPair(t *testing.T, maxFrame int) (*Peer, *Peer, net.Conn, net.Conn, func()) {
	t.Helper()
	connA, connB := net.Pipe()
	codecA, err := NewCodec(connA, connA, maxFrame)
	if err != nil {
		connA.Close()
		connB.Close()
		t.Fatalf("NewCodec A: %v", err)
	}
	codecB, err := NewCodec(connB, connB, maxFrame)
	if err != nil {
		connA.Close()
		connB.Close()
		t.Fatalf("NewCodec B: %v", err)
	}
	host, child := NewPeer(codecA, RoleHost), NewPeer(codecB, RoleChild)
	host.Start()
	child.Start()
	cleanup := func() {
		_ = host.Close()
		_ = child.Close()
		_ = connA.Close()
		_ = connB.Close()
		<-host.Done()
		<-child.Done()
	}
	return host, child, connA, connB, cleanup
}

func newCustomPeerPair(t *testing.T, hostOpts, childOpts []PeerOption) (*Peer, *Peer) {
	t.Helper()
	connA, connB := net.Pipe()
	t.Cleanup(func() { _ = connA.Close(); _ = connB.Close() })
	host := NewPeer(mustNewCodec(t, connA, connA, 0), RoleHost, hostOpts...)
	child := NewPeer(mustNewCodec(t, connB, connB, 0), RoleChild, childOpts...)
	t.Cleanup(func() { _ = host.Close(); _ = child.Close() })
	return host, child
}

func mustHandle(t *testing.T, p *Peer, method string, h Handler) {
	t.Helper()
	if err := p.Handle(method, h); err != nil {
		t.Fatal(err)
	}
}

func waitChan(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func TestPeerCallRoundTrip(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(_ context.Context, p json.RawMessage) (any, error) {
		return struct {
			Echo json.RawMessage `json:"echo"`
		}{Echo: p}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := host.Call(ctx, "echo", map[string]any{"k": "v"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var got struct {
		Echo json.RawMessage `json:"echo"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || string(got.Echo) != `{"k":"v"}` {
		t.Fatalf("echo round-trip wrong: %s err=%v", got.Echo, err)
	}
}

func TestPeerNotifyNoResponse(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	got := make(chan string, 1)
	mustHandle(t, child, "ping", func(_ context.Context, p json.RawMessage) (any, error) {
		got <- string(p)
		return nil, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := host.Notify(ctx, "ping", json.RawMessage(`{"hi":1}`)); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case s := <-got:
		if s != `{"hi":1}` {
			t.Fatalf("notify payload wrong: %s", s)
		}
	case <-time.After(time.Second):
		t.Fatal("notification handler did not run")
	}
}

type echoRes struct {
	from, in string
	err      error
}

func callEchoRole(ctx context.Context, p *Peer, method, payload string) echoRes {
	raw, err := p.Call(ctx, method, map[string]any{"p": payload})
	if err != nil {
		return echoRes{err: err}
	}
	var r struct {
		From string          `json:"from"`
		In   json.RawMessage `json:"in"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return echoRes{err: err}
	}
	return echoRes{from: r.From, in: string(r.In)}
}

func TestPerDirectionIDCorrelation(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	roleEcho := func(from string) Handler {
		return func(_ context.Context, p json.RawMessage) (any, error) {
			return map[string]any{"from": from, "in": json.RawMessage(p)}, nil
		}
	}
	mustHandle(t, host, "h.echo", roleEcho("host"))
	mustHandle(t, child, "c.echo", roleEcho("child"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	hostRes, childRes := make(chan echoRes, 1), make(chan echoRes, 1)
	go func() { hostRes <- callEchoRole(ctx, host, "c.echo", "HOST-PAYLOAD") }()
	go func() { childRes <- callEchoRole(ctx, child, "h.echo", "CHILD-PAYLOAD") }()
	hr, cr := <-hostRes, <-childRes
	if hr.err != nil || hr.from != "child" || !strings.Contains(hr.in, "HOST-PAYLOAD") {
		t.Fatalf("host result wrong: %+v", hr)
	}
	if cr.err != nil || cr.from != "host" || !strings.Contains(cr.in, "CHILD-PAYLOAD") {
		t.Fatalf("child result wrong: %+v", cr)
	}
}

type biOutcome struct {
	peerRole, respRole string
	tag                int
	err                error
}

func dispatchTagged(ctx context.Context, wg *sync.WaitGroup, p *Peer, role, method string, n int, out chan<- biOutcome) {
	for i := 1; i <= n; i++ {
		tag := i
		wg.Go(func() {
			raw, err := p.Call(ctx, method, map[string]any{"tag": tag})
			if err != nil {
				out <- biOutcome{peerRole: role, tag: tag, err: err}
				return
			}
			var r struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				out <- biOutcome{peerRole: role, tag: tag, err: err}
				return
			}
			out <- biOutcome{peerRole: role, tag: tag, respRole: r.Role}
		})
	}
}

func TestInterleavedBidirectional(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	echoHandler := func(role string) Handler {
		return func(_ context.Context, p json.RawMessage) (any, error) {
			return map[string]any{"role": role, "echo": json.RawMessage(p)}, nil
		}
	}
	mustHandle(t, host, "h", echoHandler("host"))
	mustHandle(t, child, "c", echoHandler("child"))

	const N = 16
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := make(chan biOutcome, N*2)
	var wg sync.WaitGroup
	dispatchTagged(ctx, &wg, host, "host", "c", N, out)
	dispatchTagged(ctx, &wg, child, "child", "h", N, out)
	go func() { wg.Wait(); close(out) }()

	hostGotChild, childGotHost := 0, 0
	for o := range out {
		switch {
		case o.err != nil:
			t.Errorf("peer=%s tag=%d err=%v", o.peerRole, o.tag, o.err)
		case o.peerRole == "host" && o.respRole == "child":
			hostGotChild++
		case o.peerRole == "child" && o.respRole == "host":
			childGotHost++
		default:
			t.Errorf("peer=%s tag=%d respRole=%q (misroute)", o.peerRole, o.tag, o.respRole)
		}
	}
	if hostGotChild != N || childGotHost != N {
		t.Errorf("got host=%d child=%d, want %d each", hostGotChild, childGotHost, N)
	}
}

func TestPeerInflightCapRejects(t *testing.T) {
	cappedHost, childY := newCustomPeerPair(t, []PeerOption{WithMaxInflight(2)}, nil)
	release := make(chan struct{})
	defer close(release)
	mustHandle(t, childY, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return map[string]any{"ok": true}, nil
	})
	cappedHost.Start()
	childY.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 2 {
		go func() { _, _ = cappedHost.Call(ctx, "block", nil) }()
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := cappedHost.Call(ctx, "block", nil); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("expected ErrInflightCap, got %v", err)
	}
}

func TestPeerMethodNotFoundReplies(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := host.Call(ctx, "missing", nil)
	if we := AsError(err); we == nil || we.Code != CodeMethodNotFound {
		t.Fatalf("err = %v, want CodeMethodNotFound", err)
	}
}

func TestPeerUnsolicitedRespIsFatal(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close() })
	raw, _ := json.Marshal(NewSuccessResponse(777, json.RawMessage(`{}`)))
	go func() { _, _ = connY.Write(append(raw, '\n')) }()
	waitChan(t, h.FatalDone(), time.Second, "peer did not record fatal on unsolicited response")
	if h.FatalError() == nil {
		t.Fatal("expected fatal error for unsolicited response")
	}
}

func TestPeerCloseUnblocksCalls(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	stop := make(chan struct{})
	mustHandle(t, child, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
		case <-stop:
		}
		return nil, ctx.Err()
	})
	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := host.Call(ctx, "hang", nil)
		callErr <- err
	}()
	time.Sleep(100 * time.Millisecond)
	_ = host.Close()
	close(stop)
	select {
	case err := <-callErr:
		if err == nil {
			t.Fatal("Call returned nil error on Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Call did not unblock on Close")
	}
}

func TestPeerModuleCancelCancels(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "work", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, ctx.Err()
	})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = host.Call(ctx, "work", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: "1"}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	waitChan(t, cancelled, time.Second, "handler ctx was not cancelled by module.cancel")
}

func callSquare(ctx context.Context, host *Peer, n int) error {
	raw, err := host.Call(ctx, "square", map[string]any{"n": n})
	if err != nil {
		return fmt.Errorf("call %d: %w", n, err)
	}
	var r struct {
		R int `json:"r"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("decode %d: %w", n, err)
	}
	if r.R != n*n {
		return fmt.Errorf("call %d: got %d want %d", n, r.R, n*n)
	}
	return nil
}

func TestPeerConcurrentCallsRoundTrip(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "square", func(_ context.Context, p json.RawMessage) (any, error) {
		var r struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(p, &r); err != nil {
			return nil, err
		}
		return map[string]any{"r": r.N * r.N}, nil
	})
	const N = 32
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, N)
	for i := 1; i <= N; i++ {
		n := i
		wg.Go(func() {
			if err := callSquare(ctx, host, n); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPeerHandlerReturnsError(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "generic", func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("boom") })
	mustHandle(t, child, "shaped", func(context.Context, json.RawMessage) (any, error) {
		return nil, &Error{Code: CodeInvalidParams, Message: "nope"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := host.Call(ctx, "generic", nil); AsError(err) == nil || AsError(err).Code != CodeInternalError {
		t.Fatalf("generic error wrong: %v", err)
	}
	if _, err := host.Call(ctx, "shaped", nil); AsError(err) == nil || AsError(err).Code != CodeInvalidParams {
		t.Fatalf("shaped error wrong: %v", err)
	}
}

func TestSweepPlainHandlerErrorStaysOnThisSide(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "leaky", func(context.Context, json.RawMessage) (any, error) {
		return nil, errors.New("open /srv/secret.db: permission denied")
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := host.Call(ctx, "leaky", nil)
	if we := AsError(err); we == nil || we.Code != CodeInternalError || we.Message != "internal handler error" {
		t.Fatalf("plain handler error crossed as %+v", we)
	}
}

func TestPeerEOFIsGraceful(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	_ = connY.Close()
	waitChan(t, h.Done(), time.Second, "read loop did not exit on EOF")
	if err := h.FatalError(); err != nil {
		t.Fatalf("EOF should not be fatal, got %v", err)
	}
	_ = connX.Close()
}

func TestPeerReadEOFStopsOutboundFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stdin bytes.Buffer
		host := NewPeer(mustNewCodec(t, bytes.NewReader(nil), &stdin, 0), RoleHost)
		host.Start()
		<-host.Done()
		if _, err := host.Call(t.Context(), MethodHTTP, HTTPRequestParams{Method: "POST"}); !errors.Is(err, ErrClosed) {
			t.Errorf("Call after EOF = %v, want ErrClosed", err)
		}
		if err := host.Notify(t.Context(), MethodCancel, CancelParams{RequestID: "1"}); !errors.Is(err, ErrClosed) {
			t.Errorf("Notify after EOF = %v, want ErrClosed", err)
		}
		synctest.Wait()
		if stdin.Len() != 0 {
			t.Fatalf("frames sent after EOF: %s", stdin.String())
		}
	})
}

type queuedWriteContext struct {
	context.Context
	waiting chan struct{}
}

func (c queuedWriteContext) Done() <-chan struct{} {
	c.waiting <- struct{}{}
	return c.Context.Done()
}

func TestPeerReadEOFDropsQueuedWritesButReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdout, child := io.Pipe()
		var stdin bytes.Buffer
		codec := mustNewCodec(t, stdout, &stdin, 0)
		host := NewPeer(codec, RoleHost)
		host.Start()

		codec.mu.Lock()
		ctx := queuedWriteContext{t.Context(), make(chan struct{}, 2)}
		errs := make(chan error, 2)
		go func() { _, err := host.Call(ctx, MethodHTTP, HTTPRequestParams{Method: "POST"}); errs <- err }()
		go func() { errs <- host.Notify(ctx, MethodCancel, CancelParams{RequestID: "1"}) }()
		<-ctx.waiting
		<-ctx.waiting
		if _, err := io.WriteString(child, `{"jsonrpc":"2.0","id":8,"method":"unknown"}`+"\n"); err != nil {
			t.Fatal(err)
		}
		_ = child.Close()
		<-host.Done()
		for range 2 {
			if err := <-errs; !errors.Is(err, ErrClosed) {
				t.Errorf("queued write = %v, want ErrClosed", err)
			}
		}
		codec.mu.Unlock()
		synctest.Wait()
		var reply Frame
		if err := json.Unmarshal(stdin.Bytes(), &reply); err != nil {
			t.Fatalf("expected one reply, got %q: %v", stdin.String(), err)
		}
		if reply.ID == nil || *reply.ID != 8 || reply.Error == nil || reply.Error.Code != CodeMethodNotFound {
			t.Fatalf("unexpected reply after EOF: %s", stdin.String())
		}
	})
}

func TestServeSideInflightCap(t *testing.T) {
	served, flooder := newCustomPeerPair(t, []PeerOption{WithMaxServeInflight(2)}, []PeerOption{WithMaxInflight(64)})
	release := make(chan struct{})
	mustHandle(t, served, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return map[string]any{"ok": true}, nil
	})
	served.Start()
	flooder.Start()
	type res struct {
		raw json.RawMessage
		err error
	}
	results := make(chan res, 3)
	for range 3 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			raw, err := flooder.Call(ctx, "block", nil)
			results <- res{raw, err}
		}()
	}
	var rejected *Error
	select {
	case r := <-results:
		rejected = AsError(r.err)
	case <-time.After(3 * time.Second):
		t.Fatal("no overflow rejection arrived")
	}
	if rejected == nil || rejected.Code != CodeInflightCap {
		t.Fatalf("overflow error = %v, want wire code %d", rejected, CodeInflightCap)
	}
	close(release)
	for i := range 2 {
		if r := <-results; r.err != nil {
			t.Fatalf("blocked call %d failed after release: %v", i, r.err)
		}
	}
}

func TestModuleCancelCancelsByFrameID(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "hang.until.cancelled", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			cancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return "timeout", nil
		}
	})
	ids := make(chan uint64, 1)
	go func() {
		callCtx, c := context.WithTimeout(context.Background(), 4*time.Second)
		defer c()
		_, _ = host.CallWithID(callCtx, "hang.until.cancelled", nil, func(id uint64) { ids <- id })
	}()
	frameID := <-ids
	if frameID == 0 {
		t.Fatal("CallWithID reported id 0")
	}
	time.Sleep(100 * time.Millisecond)
	notifyCtx, nCancel := context.WithTimeout(context.Background(), time.Second)
	defer nCancel()
	if err := host.Notify(notifyCtx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameID, 10)}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	waitChan(t, cancelled, 600*time.Millisecond, "module.cancel did not cancel in-flight request")
}

func TestCallWithIDReportsAssignedFrameID(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(context.Context, json.RawMessage) (any, error) { return "pong", nil })
	var first, second uint64
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := host.CallWithID(ctx, "echo", nil, func(id uint64) { first = id }); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := host.CallWithID(ctx, "echo", nil, func(id uint64) { second = id }); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if first != 1 || second != 2 {
		t.Fatalf("reported ids = %d, %d; want 1, 2", first, second)
	}

	cappedHost, cappedChild := newCustomPeerPair(t, []PeerOption{WithMaxInflight(1)}, nil)
	release := make(chan struct{})
	defer close(release)
	mustHandle(t, cappedChild, "block", func(context.Context, json.RawMessage) (any, error) { <-release; return nil, nil })
	cappedHost.Start()
	cappedChild.Start()
	go func() {
		cctx, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		_, _ = cappedHost.Call(cctx, "block", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	reported := make(chan uint64, 1)
	rejCtx, rejCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer rejCancel()
	if _, err := cappedHost.CallWithID(rejCtx, "block", nil, func(id uint64) { reported <- id }); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("capped call: err = %v, want ErrInflightCap", err)
	}
	select {
	case id := <-reported:
		t.Fatalf("onID fired with id %d for rejected call", id)
	default:
	}
}

func checkNonCanonicalCancel(t *testing.T, rid string) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "hang.until.cancelled", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			cancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
			return "survived", nil
		}
	})
	go func() {
		callCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_, _ = host.Call(callCtx, "hang.until.cancelled", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	notifyCtx, nCancel := context.WithTimeout(context.Background(), time.Second)
	defer nCancel()
	if err := host.Notify(notifyCtx, MethodCancel, CancelParams{RequestID: rid}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	select {
	case <-cancelled:
		t.Fatalf("RequestID %q cancelled frame id 1", rid)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestModuleCancelNonCanonicalRequestIDIsNoOp(t *testing.T) {
	for _, rid := range []string{"notes-1", "1-not-the-frame-id", " 1", "01", "+1"} {
		t.Run(rid, func(t *testing.T) { checkNonCanonicalCancel(t, rid) })
	}
}

func servingHost(t *testing.T) (*Peer, net.Conn, <-chan struct{}) {
	t.Helper()
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	started, done := make(chan struct{}), make(chan struct{})
	mustHandle(t, h, "wait", func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		close(done)
		return nil, ctx.Err()
	})
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close() })
	go func() { _, _ = io.Copy(io.Discard, connY) }()
	if _, err := connY.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"wait"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started, 2*time.Second, "handler never started")
	return h, connY, done
}

func TestFaultCancelsServedHandlers(t *testing.T) {
	h, raw, ended := servingHost(t)
	if _, err := raw.Write([]byte(`{"jsonrpc":"2.0","id":999,"result":{}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	<-h.FatalDone()
	waitChan(t, ended, 2*time.Second, "handler still running after protocol fault")
}

func TestCloseCancelsServedHandlers(t *testing.T) {
	h, _, ended := servingHost(t)
	_ = h.Close()
	waitChan(t, ended, 2*time.Second, "handler still running after Close")
}

func TestReadEOFCancelsServedHandlers(t *testing.T) {
	h, raw, ended := servingHost(t)
	_ = raw.Close()
	<-h.Done()
	waitChan(t, ended, 2*time.Second, "handler still running after EOF")
}

func TestServeGateRefusesRequest(t *testing.T) {
	var closed atomic.Bool
	var ran atomic.Int32
	host, child := newCustomPeerPair(t, []PeerOption{WithServeGate(func(method string) *Error {
		if closed.Load() && method == "host.x" {
			return &Error{Code: CodeCapabilityDenied, Message: "draining"}
		}
		return nil
	})}, nil)
	ok := func(context.Context, json.RawMessage) (any, error) { ran.Add(1); return "ok", nil }
	mustHandle(t, host, "host.x", ok)
	mustHandle(t, host, "host.y", ok)
	host.Start()
	child.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := child.Call(ctx, "host.x", nil); err != nil {
		t.Fatalf("open gate: %v", err)
	}
	closed.Store(true)
	if _, err := child.Call(ctx, "host.x", nil); AsError(err) == nil || AsError(err).Code != CodeCapabilityDenied {
		t.Fatalf("closed gate: err = %v", err)
	}
	if _, err := child.Call(ctx, "host.y", nil); err != nil {
		t.Fatalf("ungated method: %v", err)
	}
	if ran.Load() != 2 {
		t.Errorf("handler ran %d times, want 2", ran.Load())
	}
	if err := child.Notify(ctx, "host.x", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Call(ctx, "host.y", nil); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != 3 {
		t.Errorf("handler ran %d times, want 3", ran.Load())
	}
}

func TestServeGatePanicRefuses(t *testing.T) {
	host, child := newCustomPeerPair(t, []PeerOption{WithServeGate(func(string) *Error { panic("boom") })}, nil)
	mustHandle(t, host, "host.x", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	host.Start()
	child.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := child.Call(ctx, "host.x", nil); AsError(err) == nil {
		t.Fatalf("panicking gate: err = %v, want refusal", err)
	}
}

type answerThenExitWriter struct {
	in     *io.PipeWriter
	exit   error
	exited <-chan struct{}
}

func (w *answerThenExitWriter) Write(b []byte) (int, error) {
	if _, err := io.WriteString(w.in, `{"jsonrpc":"2.0","id":1,"result":1}`+"\n"); err != nil {
		return 0, err
	}
	_ = w.in.CloseWithError(w.exit)
	<-w.exited
	return len(b), nil
}

func callThenExit(t *testing.T, exit error) {
	t.Helper()
	inR, inW := io.Pipe()
	w := &answerThenExitWriter{in: inW, exit: exit}
	peer := NewPeer(mustNewCodec(t, inR, w, 0), RoleHost)
	w.exited = peer.Done()
	peer.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if raw, err := peer.Call(ctx, "echo", nil); err != nil || string(raw) != "1" {
		t.Fatalf("Call = %s, %v; want 1", raw, err)
	}
	if _, err := peer.Call(ctx, "echo", nil); err == nil {
		t.Fatal("a Call after the exit succeeded")
	}
}

func TestAnswerBeforeExitIsReturned(t *testing.T) {
	for name, exit := range map[string]error{"clean exit": io.EOF, "broken pipe": errors.New("file already closed")} {
		t.Run(name, func(t *testing.T) {
			for range 30 {
				callThenExit(t, exit)
			}
		})
	}
}

func TestNotifyWritesAreBounded(t *testing.T) {
	connX, connY := net.Pipe()
	defer connX.Close()
	defer connY.Close()
	p := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost, WithMaxInflight(2))
	notify := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		return p.Notify(ctx, "note", nil)
	}
	for i := range 2 {
		if err := notify(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("notify %d: %v, want DeadlineExceeded", i, err)
		}
	}
	if err := notify(); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("notify past cap: %v, want ErrInflightCap", err)
	}
	go func() { _, _ = io.Copy(io.Discard, connY) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := notify()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("notify after reader resumed: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCallDoneCtxAllocatesNoID(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if _, err := host.CallWithID(ctx, "anything", nil, func(uint64) { called = true }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func blockedWritePeer(t *testing.T, inflight int) (*Peer, *io.PipeReader) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = outR.Close(); _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, outW, 0), RoleHost, WithMaxInflight(inflight))
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	return peer, outR
}

func TestCallReturnsWhileWriteBlocked(t *testing.T) {
	peer, _ := blockedWritePeer(t, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	errc := make(chan error, 1)
	go func() { _, err := peer.Call(ctx, "echo", nil); errc <- err }()
	select {
	case err := <-errc:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Call ignored deadline while write blocked")
	}
}

func TestAbandonedWriteKeepsInflightSlot(t *testing.T) {
	peer, outR := blockedWritePeer(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := peer.Call(ctx, "echo", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first call err = %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if _, err := peer.Call(ctx2, "echo", nil); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("second call err = %v, want ErrInflightCap", err)
	}
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := peer.Call(c, "echo", nil)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if !errors.Is(err, ErrInflightCap) || time.Now().After(deadline) {
			t.Fatalf("slot recovery failed: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWrittenCallsFreeTheirSlot(t *testing.T) {
	peer, outR := blockedWritePeer(t, 1)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		_, err := peer.Call(ctx, "echo", nil)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("call %d err = %v, want DeadlineExceeded", i, err)
		}
	}
}

func TestExpiredCallSendsNothing(t *testing.T) {
	peer, outR := blockedWritePeer(t, 4)
	got := make(chan int, 1)
	go func() { buf := make([]byte, 64); n, _ := outR.Read(buf); got <- n }()
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := peer.Call(expired, "echo", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want Canceled", err)
	}
	select {
	case n := <-got:
		t.Fatalf("an expired Call wrote %d bytes", n)
	case <-time.After(100 * time.Millisecond):
	}
}

type answerFirstWriter struct{ in *io.PipeWriter }

func (w answerFirstWriter) Write(b []byte) (int, error) {
	var req struct {
		ID uint64 `json:"id"`
	}
	if err := json.Unmarshal(b, &req); err != nil {
		return 0, err
	}
	go func() { _, _ = fmt.Fprintf(w.in, `{"jsonrpc":"2.0","id":%d,"result":1}`+"\n", req.ID) }()
	time.Sleep(50 * time.Millisecond)
	return len(b), nil
}

func TestAnsweredCallFreesSlotBeforeReturn(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, answerFirstWriter{in: inW}, 0), RoleHost, WithMaxInflight(1))
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := peer.Call(ctx, "echo", nil)
		cancel()
		if err != nil {
			t.Fatalf("call %d err = %v", i, err)
		}
	}
}

func TestCloseEndsBlockedCall(t *testing.T) {
	peer, _ := blockedWritePeer(t, 4)
	errc := make(chan error, 1)
	go func() { _, err := peer.Call(context.Background(), "echo", nil); errc <- err }()
	time.Sleep(20 * time.Millisecond)
	_ = peer.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v, want ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close left a Call blocked on its write")
	}
}
