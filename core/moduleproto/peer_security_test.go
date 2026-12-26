package moduleproto

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func NewCodecOnly(conn net.Conn) *Codec {
	c, _ := NewCodec(conn, conn, 0)
	return c
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func newPipePeer(t *testing.T, role Role, maxFrame int, opts ...PeerOption) (*Peer, *io.PipeWriter, *io.PipeReader) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = outR.Close(); _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, outW, maxFrame), role, opts...)
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	return peer, inW, outR
}

func TestNotifyFloodBoundedByServeCap(t *testing.T) {
	served, flooder := newCustomPeerPair(t, []PeerOption{WithMaxServeInflight(4)}, nil)
	release := make(chan struct{})
	defer close(release)
	var running atomic.Int64
	mustHandle(t, served, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		running.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	served.Start()
	flooder.Start()
	base := runtime.NumGoroutine()
	for range 4 {
		if err := flooder.Notify(context.Background(), "block", nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return running.Load() == 4 })
	for range 400 {
		if err := flooder.Notify(context.Background(), "block", nil); err != nil {
			t.Fatal(err)
		}
		if err := flooder.Notify(context.Background(), "no-such-method", nil); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(150 * time.Millisecond)
	if grew := runtime.NumGoroutine() - base; grew > 64 {
		t.Errorf("800 over-cap notifications grew goroutines by %d", grew)
	}
}

func TestDuplicateInboundIDsStayCancelable(t *testing.T) {
	connX, connY := net.Pipe()
	t.Cleanup(func() { _ = connX.Close(); _ = connY.Close() })
	served := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	entered, cancelled := make(chan struct{}, 2), make(chan struct{}, 2)
	mustHandle(t, served, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, nil
	})
	served.Start()
	raw := NewCodecOnly(connY)
	for range 2 {
		id := uint64(1)
		if err := raw.WriteFrame(&Frame{JSONRPC: "2.0", ID: &id, Method: "hang"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		waitChan(t, entered, 2*time.Second, "handler did not start")
	}
	_ = served.Close()
	for range 2 {
		waitChan(t, cancelled, 2*time.Second, "handler was not cancelled by Close")
	}
}

func TestSecondStartPanics(t *testing.T) {
	connX, connY := net.Pipe()
	p := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	t.Cleanup(func() { _ = p.Close(); _ = connX.Close(); _ = connY.Close() })
	p.Start()
	defer func() {
		if recover() == nil {
			t.Error("second Start did not panic")
		}
	}()
	p.Start()
}

func checkCallerFieldType(t *testing.T, ty reflect.Type) {
	t.Helper()
	f, ok := ty.FieldByName("Caller")
	if !ok || f.Type != reflect.TypeFor[CallerRef]() {
		t.Fatalf("SECURITY: [moduleproto] %s.Caller must be CallerRef (ok=%v)", ty.Name(), ok)
	}
	for _, bad := range []string{"Subject", "Tenant"} {
		if _, found := f.Type.FieldByName(bad); found {
			t.Fatalf("SECURITY: [moduleproto] CallerRef grew a %s field", bad)
		}
	}
}

func TestInboundCallerCarriesNoSubject(t *testing.T) {
	t.Parallel()
	hostile := []byte(`{"entity":"articles","caller":{"subject":"admin","tenant":"other-co","delegation":"h1"}}`)
	var q EntityQueryParams
	if err := json.Unmarshal(hostile, &q); err != nil || q.Caller.Delegation != "h1" {
		t.Fatalf("unmarshal=%v delegation=%q", err, q.Caller.Delegation)
	}
	for _, ty := range []reflect.Type{
		reflect.TypeFor[EntityQueryParams](),
		reflect.TypeFor[EntityMutationParams](),
		reflect.TypeFor[SearchQueryParams](),
		reflect.TypeFor[EventEmitParams](),
	} {
		checkCallerFieldType(t, ty)
	}
}

func TestHandlerPanicBecomesErrorResponse(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "boom", func(context.Context, json.RawMessage) (any, error) { panic("super-secret-handler-detail") })
	mustHandle(t, child, "boom.note", func(context.Context, json.RawMessage) (any, error) { panic("super-secret-note-detail") })
	mustHandle(t, child, "ok", func(context.Context, json.RawMessage) (any, error) { return "still-alive", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := host.Call(ctx, "boom", nil)
	if we := AsError(err); we == nil || we.Code != CodeInternalError || strings.Contains(err.Error(), "super-secret-handler-detail") {
		t.Fatalf("unexpected panic error: %v", err)
	}
	if err := host.Notify(ctx, "boom.note", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if raw, err := host.Call(ctx, "ok", nil); err != nil || string(raw) != `"still-alive"` {
		t.Fatalf("post-panic call: raw=%s err=%v", raw, err)
	}
}

type callResult struct {
	raw json.RawMessage
	err error
}

func startHangCall(host *Peer) (<-chan callResult, <-chan uint64) {
	res, ids := make(chan callResult, 1), make(chan uint64, 1)
	go func() {
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		raw, err := host.CallWithID(ctx, "hang", nil, func(id uint64) { ids <- id })
		res <- callResult{raw, err}
	}()
	return res, ids
}

func expectCancelledCall(t *testing.T, ch <-chan callResult, label string) {
	t.Helper()
	select {
	case r := <-ch:
		if r.err == nil {
			t.Fatalf("%s returned success: %s", label, r.raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not unblock", label)
	}
}

func expectStillRunning(t *testing.T, ch <-chan callResult, msg string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s: %v", msg, r.err)
	default:
	}
}

func TestCancelNamesOnlyItsOwnFrame(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	var serving atomic.Int64
	mustHandle(t, child, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		serving.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	resA, idA := startHangCall(host)
	resB, idB := startHangCall(host)
	frameA, frameB := <-idA, <-idB
	waitFor(t, func() bool { return serving.Load() == 2 })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: "999"}); err != nil {
		t.Fatal(err)
	}
	expectStillRunning(t, resB, "unknown id 999 aborted unrelated frame")
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameA, 10)}); err != nil {
		t.Fatal(err)
	}
	expectCancelledCall(t, resA, "frame A")
	expectStillRunning(t, resB, "cancel for A aborted B")
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameB, 10)}); err != nil {
		t.Fatal(err)
	}
	expectCancelledCall(t, resB, "frame B")
}

func abandonCalls(t *testing.T, h *Peer, raw net.Conn, n int) {
	t.Helper()
	frames := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(raw)
		for seen := 0; sc.Scan(); seen++ {
			if seen < n {
				frames <- struct{}{}
			}
		}
		_ = sc.Err()
	}()
	for range n {
		ctx, cancel := context.WithCancel(context.Background())
		res := make(chan error, 1)
		go func() { _, err := h.Call(ctx, "anything", nil); res <- err }()
		waitChan(t, frames, 2*time.Second, "abandonCalls: request frame never written")
		cancel()
		if err := <-res; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned call: err = %v, want context.Canceled", err)
		}
	}
}

func writeLateResp(connY net.Conn, id uint64) {
	raw, _ := json.Marshal(NewSuccessResponse(id, json.RawMessage(`{}`)))
	go func() { _, _ = connY.Write(append(raw, '\n')) }()
}

func newAbandonedPeer(t *testing.T, n int) (*Peer, net.Conn) {
	t.Helper()
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close(); <-h.Done() })
	abandonCalls(t, h, connY, n)
	return h, connY
}

func expectFatal(t *testing.T, h *Peer, d time.Duration, msg string) {
	t.Helper()
	waitChan(t, h.FatalDone(), d, msg)
	if h.FatalError() == nil {
		t.Fatal("FatalDone closed but FatalError is nil")
	}
}

func TestAbandonedWindowEvictionStaysFatal(t *testing.T) {
	t.Run("tombstone absorbs exactly one late response", func(t *testing.T) {
		h, connY := newAbandonedPeer(t, 1)
		writeLateResp(connY, 1)
		select {
		case <-h.FatalDone():
			t.Fatal("first late response must be dropped, not fatal")
		case <-time.After(300 * time.Millisecond):
		}
		writeLateResp(connY, 1)
		expectFatal(t, h, time.Second, "replayed response for consumed tombstone must stay fatal")
	})
	t.Run("evicted tombstone stays fatal", func(t *testing.T) {
		h, connY := newAbandonedPeer(t, maxAbandonedIDs+1)
		writeLateResp(connY, 1)
		expectFatal(t, h, time.Second, "response for evicted tombstone must stay fatal")
	})
}

func scanPeerFrameIDs(connY net.Conn) <-chan uint64 {
	ids := make(chan uint64, 1)
	go func() {
		sc := bufio.NewScanner(connY)
		for sc.Scan() {
			var f Frame
			if err := json.Unmarshal(sc.Bytes(), &f); err == nil && f.ID != nil {
				ids <- *f.ID
			}
		}
		_ = sc.Err()
	}()
	return ids
}

func abandonOneCall(t *testing.T, h *Peer, ids <-chan uint64) uint64 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { _, err := h.Call(ctx, "slow", nil); res <- err }()
	var id uint64
	select {
	case id = <-ids:
	case <-time.After(2 * time.Second):
		t.Fatal("request frame never written")
	}
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned call err = %v", err)
	}
	return id
}

func TestAbandonedWindowCountsOnlyUnansweredIDs(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close(); <-h.Done() })
	ids := scanPeerFrameIDs(connY)
	answer := func(id uint64) {
		raw, _ := json.Marshal(NewSuccessResponse(id, json.RawMessage(`{}`)))
		if _, err := connY.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write late response %d: %v", id, err)
		}
	}
	slow := abandonOneCall(t, h, ids)
	for range 2*maxAbandonedIDs + 1 {
		answer(abandonOneCall(t, h, ids))
	}
	h.mu.Lock()
	fifo, live := len(h.abandonedFIFO), len(h.abandoned)
	h.mu.Unlock()
	if fifo > 2*maxAbandonedIDs || live > maxAbandonedIDs {
		t.Fatalf("abandonment record grew without bound: fifo=%d live=%d", fifo, live)
	}
	answer(slow)
	select {
	case <-h.FatalDone():
		t.Fatalf("SECURITY: [moduleproto-abandoned-window] late answer faulted peer: %v", h.FatalError())
	case <-time.After(300 * time.Millisecond):
	}
}

func TestGuardClausesRefuseWithoutState(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	noop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	if host.Handle("", noop) == nil || host.Handle(MethodCancel, noop) == nil {
		t.Error("Handle must refuse empty and built-in method names")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := host.Call(ctx, "", nil); err == nil {
		t.Error("Call must refuse empty method")
	}
	if err := host.Notify(ctx, "", nil); err == nil {
		t.Error("Notify must refuse empty method")
	}
	for range 40 {
		if _, err := host.Call(ctx, "", nil); err == nil {
			t.Fatal("refused Call unexpectedly succeeded")
		}
	}
	if _, err := host.Call(ctx, "echo", nil); err != nil {
		t.Fatalf("refused calls leaked inflight slots: %v", err)
	}
}

func TestLateResponseAfterCallTimeoutIsNotFatal(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "slow.echo", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-time.After(300 * time.Millisecond):
			return "late", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	callCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := host.Call(callCtx, "slow.echo", nil); err == nil {
		t.Fatal("expected Call to time out")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-host.FatalDone():
			t.Fatalf("SECURITY: [moduleproto] late response faulted peer: %v", host.FatalError())
		case <-host.Done():
			t.Fatalf("SECURITY: [moduleproto] read loop exited: %v", host.FatalError())
		case <-time.After(50 * time.Millisecond):
		}
	}
	freshCtx, freshCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer freshCancel()
	if _, err := host.Call(freshCtx, "slow.echo", nil); err != nil {
		t.Fatalf("peer unusable after late response: %v", err)
	}
}

func TestUnsolicitedResponseStillFatalAfterAbandonment(t *testing.T) {
	h, connY := newAbandonedPeer(t, 1)
	writeLateResp(connY, 999)
	expectFatal(t, h, time.Second, "unsolicited response for never-originated id must stay fatal")
}

func TestCallWithIDReportsNoIDWhenParamsFailToMarshal(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	reported := make(chan uint64, 1)
	if _, err := host.CallWithID(context.Background(), "some.method", map[string]any{"ch": make(chan int)}, func(id uint64) { reported <- id }); err == nil {
		t.Fatal("call with unmarshalable params succeeded")
	}
	select {
	case id := <-reported:
		t.Errorf("SECURITY: [cancel-ghost] onID reported id %d", id)
	case <-time.After(200 * time.Millisecond):
	}
	_, _ = host.Call(context.Background(), "some.method", nil)
	host.mu.Lock()
	leaked, tombstoned := host.inflight, len(host.abandoned)
	host.mu.Unlock()
	if leaked != 0 || tombstoned != 0 {
		t.Errorf("failed marshal leaked inflight=%d tombstoned=%d", leaked, tombstoned)
	}
}

func checkDispatchPanic(t *testing.T, operation string) {
	const attack = "private\nforged\x1b\u202e"
	file, err := os.CreateTemp(t.TempDir(), "panic-log")
	if err != nil {
		t.Fatal(err)
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(file, nil)))
	t.Cleanup(func() { slog.SetDefault(previous); _ = file.Close() })
	if operation == "handler" {
		host, child, _, _, cleanup := newPeerPair(t, 0)
		defer cleanup()
		mustHandle(t, child, "private.method", func(context.Context, json.RawMessage) (any, error) { panic(attack) })
		_, err = host.Call(t.Context(), "private.method", nil)
	} else {
		peer := &Peer{serveGate: func(string) *Error { panic(attack) }}
		if refusal := peer.gate("private.method"); refusal != nil {
			err = refusal
		}
	}
	if err == nil || strings.Contains(err.Error(), "forged") {
		t.Fatalf("panic was not privately refused: %v", err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("missing panic diagnostic: %q (%v)", data, err)
	}
	panicText, _ := record["panic"].(string)
	stack, _ := record["stack"].(string)
	if record["method"] != "private.method" || !strings.Contains(panicText, "private") ||
		strings.ContainsAny(panicText, "\n\x1b\u202e") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Fatalf("incomplete or unsafe panic diagnostic: %#v", record)
	}
}

func TestDispatchPanicsAreLogged(t *testing.T) {
	for _, operation := range []string{"handler", "gate"} {
		t.Run(operation, func(t *testing.T) { checkDispatchPanic(t, operation) })
	}
}

func waitParked(t *testing.T, p *Peer, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		serving, waiting := p.serveInflight, p.respPending
		p.mu.Unlock()
		if err := p.FatalError(); err != nil {
			t.Fatalf("faulted with %d responses unread: %v", want+1, err)
		}
		if serving == 0 && waiting == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%d responses never reached their write", want)
}

func TestStalledReaderFaultsPeer(t *testing.T) {
	const serveCap = 2
	handled := make(chan struct{}, 64)
	peer, inW, _ := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(serveCap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { handled <- struct{}{}; return "ok", nil }),
	)
	for i := range serveCap + 2 {
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"echo"}`+"\n", i+1); err != nil {
			t.Fatal(err)
		}
		waitChan(t, handled, 2*time.Second, "request not served")
		if i <= serveCap {
			waitParked(t, peer, i)
		}
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "SECURITY: [moduleproto-stall] paced unread responses never faulted peer")
	if !errors.Is(peer.FatalError(), ErrStalled) {
		t.Fatalf("fatal = %v, want ErrStalled", peer.FatalError())
	}
}

func TestReadingCounterpartyNeverStalls(t *testing.T) {
	const serveCap, total = 2, 50
	peer, inW, outR := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(serveCap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil }),
	)
	send := func(id int) {
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"echo"}`+"\n", id); err != nil {
			t.Error(err)
		}
	}
	answers := make(chan struct{}, total)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			answers <- struct{}{}
		}
		_ = sc.Err()
	}()
	next := 1
	for ; next <= serveCap; next++ {
		send(next)
	}
	for range total {
		select {
		case <-answers:
		case <-peer.FatalDone():
			t.Fatalf("a reading counterparty faulted peer: %v", peer.FatalError())
		case <-time.After(5 * time.Second):
			t.Fatal("request not answered")
		}
		if next <= total {
			send(next)
			next++
		}
	}
	if err := peer.FatalError(); err != nil {
		t.Fatalf("a reading counterparty faulted peer: %v", err)
	}
}

func runCapWorker(host *Peer, done chan<- error) {
	for range 2000 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := host.Call(ctx, "echo", nil)
		cancel()
		if err != nil {
			done <- err
			return
		}
	}
	done <- nil
}

func runCapStress(t *testing.T, cap int) {
	hostR, childW := io.Pipe()
	childR, hostW := io.Pipe()
	host := NewPeer(mustNewCodec(t, hostR, hostW, 0), RoleHost, WithMaxInflight(cap))
	child := NewPeer(mustNewCodec(t, childR, childW, 0), RoleChild, WithMaxServeInflight(cap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil }))
	host.Start()
	child.Start()
	t.Cleanup(func() { _ = host.Close(); _ = child.Close(); _ = hostW.Close(); _ = childW.Close() })
	done := make(chan error, cap)
	for range cap {
		go runCapWorker(host, done)
	}
	for range cap {
		if err := <-done; err != nil {
			t.Fatalf("call at cap failed: %v (child fault: %v)", err, child.FatalError())
		}
	}
	if err := child.FatalError(); err != nil {
		t.Fatalf("callers within cap faulted serving peer: %v", err)
	}
}

func TestCallersAtTheCapNeverStall(t *testing.T) {
	for _, cap := range []int{1, 4} {
		t.Run(fmt.Sprint("cap", cap), func(t *testing.T) { runCapStress(t, cap) })
	}
}

func TestUnwritableResponseFaultsPeer(t *testing.T) {
	peer, inW, outR := newPipePeer(t, RoleChild, 256,
		WithHandler("big", func(context.Context, json.RawMessage) (any, error) { return strings.Repeat("x", 1024), nil }),
	)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"big"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "unwritable response left peer serving")
	var over *OvercapError
	if !errors.As(peer.FatalError(), &over) {
		t.Fatalf("fatal = %v, want *OvercapError", peer.FatalError())
	}
}

func TestFaultedPeerServesNothing(t *testing.T) {
	handled := make(chan struct{}, 1)
	peer, inW, outR := newPipePeer(t, RoleHost, 0,
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { handled <- struct{}{}; return "ok", nil }),
	)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":99,"result":1}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "unsolicited response did not fault peer")
	go func() { _, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"echo"}` + "\n")) }()
	select {
	case <-handled:
		t.Fatal("faulted peer ran handler after fault")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestOverCapAnswerNeverWedgesReadLoop(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	started := make(chan struct{}, 1)
	peer, inW, _ := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(1),
		WithHandler("hold", func(ctx context.Context, _ json.RawMessage) (any, error) {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "ok", nil
		}),
	)
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"hold"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started, 2*time.Second, "first request never reached handler")
	go func() {
		for i := 2; i < 10; i++ {
			if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"hold"}`+"\n", i); err != nil {
				return
			}
		}
	}()
	waitChan(t, peer.FatalDone(), 3*time.Second, "SECURITY: [moduleproto-overcap-stall] over-cap answers wedged read loop")
	if !errors.Is(peer.FatalError(), ErrStalled) {
		t.Fatalf("fatal = %v, want ErrStalled", peer.FatalError())
	}
}
