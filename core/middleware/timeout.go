package middleware

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

type precompressedFlateWriter interface {
	WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error)
}

type timeoutPreFlateSeg struct {
	offset     int
	flateBytes []byte
	rawCRC     uint32
	raw        string
}

type timeoutWriter struct {
	w                                                     http.ResponseWriter
	mu                                                    sync.Mutex
	h                                                     http.Header
	body                                                  *bytes.Buffer
	pregz                                                 []timeoutPreFlateSeg
	code                                                  int
	wroteHeader, streaming, hijacking, timedOut, returned bool
	hijackDone                                            *sync.Cond
}

const (
	maxPooledBody         = 1 << 20
	maxIdleTimeoutWorkers = 12
	timeoutWorkerIdleTTL  = 500 * time.Millisecond
)

var (
	timeoutBodies       = sync.Pool{New: func() any { return new(bytes.Buffer) }}
	errWriteAfterReturn = errors.New("timeout middleware: write after the handler returned")
	timeoutWorkCh       = make(chan *timeoutRun)
	timeoutIdleWorkers  atomic.Int32
	timeoutTimers       sync.Pool
)

func newTimeoutWriter(w http.ResponseWriter) *timeoutWriter {
	return &timeoutWriter{w: w, h: w.Header().Clone(), body: timeoutBodies.Get().(*bytes.Buffer), code: http.StatusOK}
}

func (tw *timeoutWriter) release() {
	tw.mu.Lock()
	tw.freeBodyLocked()
	tw.pregz, tw.returned = nil, true
	tw.mu.Unlock()
}

func (tw *timeoutWriter) freeBodyLocked() {
	b := tw.body
	tw.body = nil
	if b != nil && poolableBody(b) {
		b.Reset()
		timeoutBodies.Put(b)
	}
}

func poolableBody(b *bytes.Buffer) bool               { return b.Cap() <= maxPooledBody }
func (tw *timeoutWriter) Header() http.Header         { return tw.h }
func (tw *timeoutWriter) Unwrap() http.ResponseWriter { return tw.w }

func (tw *timeoutWriter) checkOpenLocked() error {
	if tw.timedOut {
		return http.ErrHandlerTimeout
	}
	if tw.returned {
		return errWriteAfterReturn
	}
	return nil
}

func (tw *timeoutWriter) WriteHeader(code int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut || tw.returned || tw.wroteHeader || (code >= 100 && code < 200 && code != http.StatusSwitchingProtocols) {
		return
	}
	tw.wroteHeader, tw.code = true, code
	if tw.streaming {
		tw.copyHeadersToUnderlyingLocked()
		tw.w.WriteHeader(code)
	}
}

func (tw *timeoutWriter) writeGuarded(streamFn, bufFn func() (int, error)) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if err := tw.checkOpenLocked(); err != nil {
		return 0, err
	}
	tw.wroteHeader = true
	if tw.streaming {
		return streamFn()
	}
	return bufFn()
}

func (tw *timeoutWriter) Write(p []byte) (int, error) {
	return tw.writeGuarded(func() (int, error) { return tw.w.Write(p) }, func() (int, error) { return tw.body.Write(p) })
}

func (tw *timeoutWriter) WriteString(s string) (int, error) {
	return tw.writeGuarded(func() (int, error) { return io.WriteString(tw.w, s) }, func() (int, error) { return tw.body.WriteString(s) })
}

func (tw *timeoutWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	return tw.writeGuarded(
		func() (int, error) { return writePreFlateOrRaw(tw.w, flateBytes, rawCRC, raw) },
		func() (int, error) {
			if len(flateBytes) == 0 {
				return tw.body.WriteString(raw)
			}
			tw.pregz = append(tw.pregz, timeoutPreFlateSeg{tw.body.Len(), flateBytes, rawCRC, raw})
			return len(raw), nil
		},
	)
}

func writePreFlateOrRaw(w http.ResponseWriter, flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if pw, ok := w.(precompressedFlateWriter); ok && len(flateBytes) > 0 {
		return pw.WritePrecompressedDeflate(flateBytes, rawCRC, raw)
	}
	return io.WriteString(w, raw)
}

func (tw *timeoutWriter) Flush() { _ = tw.FlushError() }

func (tw *timeoutWriter) FlushError() error {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if err := tw.checkOpenLocked(); err != nil {
		return err
	}
	if !tw.streaming {
		tw.streaming = true
		err := tw.commitBufferedLocked()
		tw.freeBodyLocked()
		if err != nil {
			return err
		}
	}
	return http.NewResponseController(tw.w).Flush()
}

func (tw *timeoutWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	tw.mu.Lock()
	if tw.timedOut {
		tw.mu.Unlock()
		return nil, nil, fmt.Errorf("timeout middleware: response already timed out")
	}
	if tw.returned {
		tw.mu.Unlock()
		return nil, nil, errWriteAfterReturn
	}
	tw.hijacking = true
	tw.mu.Unlock()
	var (
		conn net.Conn
		rw   *bufio.ReadWriter
		err  error
		ok   bool
	)
	defer func() {
		tw.mu.Lock()
		tw.hijacking = false
		if ok && err == nil {
			tw.streaming = true
			tw.freeBodyLocked()
		}
		if tw.hijackDone != nil {
			tw.hijackDone.Broadcast()
		}
		tw.mu.Unlock()
	}()
	conn, rw, err = http.NewResponseController(tw.w).Hijack()
	ok = true
	if errors.Is(err, http.ErrNotSupported) {
		return nil, nil, fmt.Errorf("timeout middleware: underlying ResponseWriter does not support hijacking")
	}
	return conn, rw, err
}

func (tw *timeoutWriter) copyHeadersToUnderlyingLocked() {
	dst := tw.w.Header()
	for k := range dst {
		if _, ok := tw.h[k]; !ok {
			delete(dst, k)
		}
	}
	maps.Copy(dst, tw.h)
}

func (tw *timeoutWriter) commitBufferedLocked() error {
	tw.copyHeadersToUnderlyingLocked()
	if tw.wroteHeader {
		tw.w.WriteHeader(tw.code)
	}
	if len(tw.pregz) > 0 {
		return tw.commitSegmentsLocked()
	}
	if tw.body != nil && tw.body.Len() > 0 {
		_, err := tw.body.WriteTo(tw.w)
		return err
	}
	return nil
}

func (tw *timeoutWriter) commitSegmentsLocked() error {
	var rawBuf []byte
	if tw.body != nil {
		rawBuf = tw.body.Bytes()
	}
	pos, writeErr := 0, error(nil)
	for _, seg := range tw.pregz {
		if seg.offset > pos {
			if _, err := tw.w.Write(rawBuf[pos:seg.offset]); err != nil {
				writeErr = err
				break
			}
			pos = seg.offset
		}
		if _, err := writePreFlateOrRaw(tw.w, seg.flateBytes, seg.rawCRC, seg.raw); err != nil {
			writeErr = err
			break
		}
	}
	if writeErr == nil && pos < len(rawBuf) {
		_, writeErr = tw.w.Write(rawBuf[pos:])
	}
	if tw.body != nil {
		tw.body.Reset()
	}
	tw.pregz = nil
	return writeErr
}

func (tw *timeoutWriter) finish() {
	tw.mu.Lock()
	if !tw.timedOut && !tw.streaming {
		_ = tw.commitBufferedLocked()
	}
	tw.mu.Unlock()
	tw.release()
}

func (tw *timeoutWriter) expire() bool {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	for tw.hijacking {
		if tw.hijackDone == nil {
			tw.hijackDone = sync.NewCond(&tw.mu)
		}
		tw.hijackDone.Wait()
	}
	if tw.streaming || tw.timedOut {
		return false
	}
	tw.timedOut = true
	prepareErrorHeaders(tw.w.Header())
	return true
}

type handlerPanic struct {
	v     any
	stack []byte
}

func (p handlerPanic) Error() string { return textsafe.Recovered(p.v) }
func (p handlerPanic) Unwrap() error { e, _ := p.v.(error); return e }

func (tw *timeoutWriter) reraise(v any, stack []byte) any {
	if v == http.ErrAbortHandler {
		return v
	}
	if inner, ok := v.(handlerPanic); ok {
		v, stack = inner.v, inner.stack
	}
	tw.mu.Lock()
	streamed := tw.streaming
	tw.mu.Unlock()
	if _, ok := v.(abortedStream); streamed && !ok {
		v = abortedStream{v}
	}
	return handlerPanic{v: v, stack: stack}
}

type timeoutCtx struct {
	parent context.Context
	mu     sync.Mutex
	done   chan struct{}
	err    error
}

func (c *timeoutCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *timeoutCtx) Done() <-chan struct{}       { return c.done }
func (c *timeoutCtx) Value(key any) any           { return c.parent.Value(key) }
func (c *timeoutCtx) Err() error                  { c.mu.Lock(); defer c.mu.Unlock(); return c.err }

func (c *timeoutCtx) cancel(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
}

// RouteTimeout is the router's per-route timeout for a request: Budget > 0 replaces the Timeout duration, Budget <= 0 exempts the request; Method and Pattern name the route in the timeout log.
type RouteTimeout struct {
	Method, Pattern string
	Budget          time.Duration
}

type routeTimeoutKey struct{}

// WithRouteTimeout returns ctx carrying rt for the Timeout middleware.
func WithRouteTimeout(ctx context.Context, rt RouteTimeout) context.Context {
	return context.WithValue(ctx, routeTimeoutKey{}, rt)
}

// RouteTimeoutFromContext returns the RouteTimeout the router put on ctx, if any.
func RouteTimeoutFromContext(ctx context.Context) (RouteTimeout, bool) {
	rt, ok := ctx.Value(routeTimeoutKey{}).(RouteTimeout)
	return rt, ok
}

func handlerAlreadyFinished(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func handlerBeatTheDeadline(done <-chan struct{}, finishedAt *time.Time, deadline time.Time) bool {
	return handlerAlreadyFinished(done) && finishedAt.Before(deadline)
}

type timeoutRun struct {
	next       http.Handler
	w          http.ResponseWriter
	r          *http.Request
	tw         *timeoutWriter
	ctx        *timeoutCtx
	done       chan struct{}
	childPanic any
	childStack []byte
	finishedAt time.Time
}

func timeoutWorkerLoop(run *timeoutRun) {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		run.exec()
		if timeoutIdleWorkers.Add(1) > maxIdleTimeoutWorkers {
			timeoutIdleWorkers.Add(-1)
			return
		}
		if timer == nil {
			timer = time.NewTimer(timeoutWorkerIdleTTL)
		} else {
			timer.Reset(timeoutWorkerIdleTTL)
		}
		select {
		case run = <-timeoutWorkCh:
			timeoutIdleWorkers.Add(-1)
			timer.Stop()
		case <-timer.C:
			timeoutIdleWorkers.Add(-1)
			return
		}
	}
}

func (tr *timeoutRun) exec() {
	defer func() {
		if v := recover(); v != nil {
			tr.childPanic = v
			if v != http.ErrAbortHandler {
				tr.childStack = debug.Stack()
			}
		}
		tr.finishedAt = time.Now()
		close(tr.done)
	}()
	tr.next.ServeHTTP(tr.tw, tr.r.WithContext(tr.ctx))
}

// Timeout returns middleware that answers 504 when the handler has not finished within d (or the route's RouteTimeout); zero or less means no deadline, and a response that flushed or hijacked is no longer bound by it.
func Timeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			effective, rt, hasRoute := d, RouteTimeout{}, false
			if rrt, ok := RouteTimeoutFromContext(r.Context()); ok {
				effective, rt, hasRoute = max(rrt.Budget, 0), rrt, true
			}
			if effective <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			serveWithTimeout(next, w, r, effective, rt, hasRoute)
		})
	}
}

func borrowTimeoutTimer(d time.Duration) *time.Timer {
	if v := timeoutTimers.Get(); v != nil {
		t := v.(*time.Timer)
		t.Reset(d)
		return t
	}
	return time.NewTimer(d)
}

func returnTimeoutTimer(t *time.Timer) {
	t.Stop()
	timeoutTimers.Put(t)
}

func serveWithTimeout(next http.Handler, w http.ResponseWriter, r *http.Request, effective time.Duration, rt RouteTimeout, hasRoute bool) {
	ctx := &timeoutCtx{parent: r.Context(), done: make(chan struct{})}
	defer ctx.cancel(context.Canceled)
	defer context.AfterFunc(r.Context(), func() { ctx.cancel(r.Context().Err()) })()
	deadline := time.Now().Add(effective)
	timer := borrowTimeoutTimer(effective)
	defer returnTimeoutTimer(timer)

	run := &timeoutRun{next: next, w: w, r: r, tw: newTimeoutWriter(w), ctx: ctx, done: make(chan struct{})}
	select {
	case timeoutWorkCh <- run:
	default:
		go timeoutWorkerLoop(run)
	}
	select {
	case <-run.done:
		run.finishCompleted(deadline)
	case <-r.Context().Done():
		run.abandon(r.Context().Err())
	case <-timer.C:
		run.handleTimerFired(deadline, effective, rt, hasRoute)
	}
}

func (tr *timeoutRun) reraiseIfPanicked() {
	if tr.childPanic != nil {
		tr.tw.release()
		panic(tr.tw.reraise(tr.childPanic, tr.childStack))
	}
}

func (tr *timeoutRun) finishCompleted(deadline time.Time) {
	tr.reraiseIfPanicked()
	if !tr.finishedAt.Before(deadline) {
		tr.abandon(context.DeadlineExceeded)
		return
	}
	tr.tw.finish()
}

func (tr *timeoutRun) handleTimerFired(deadline time.Time, effective time.Duration, rt RouteTimeout, hasRoute bool) {
	if handlerBeatTheDeadline(tr.done, &tr.finishedAt, deadline) {
		tr.reraiseIfPanicked()
		tr.tw.finish()
		return
	}
	if tr.abandon(context.DeadlineExceeded) {
		attrs := []any{
			"method", textsafe.Truncate(safeLogMethod(tr.r.Method), maxRecoveryMethodLen),
			"path", textsafe.Truncate(safeLogPath(tr.r.URL.Path), maxRecoveryPathLen),
			"timeout", effective,
		}
		if hasRoute && rt.Pattern != "" {
			attrs = append(attrs, "pattern", rt.Pattern)
		}
		slog.Warn("request timeout", attrs...)
	}
}

func (tr *timeoutRun) abandon(cause error) bool {
	if !tr.tw.expire() {
		<-tr.done
		tr.reraiseIfPanicked()
		tr.tw.release()
		return false
	}
	tr.ctx.cancel(cause)
	i18n.HTTPError(tr.w, tr.r, http.StatusGatewayTimeout, i18n.StatusPhrase(http.StatusGatewayTimeout))
	go func() {
		<-tr.done
		tr.tw.release()
		if tr.childPanic != nil {
			slog.Error("panic in timed-out handler",
				"error", textsafe.Recovered(tr.childPanic),
				"path", textsafe.Truncate(safeLogPath(tr.r.URL.Path), maxRecoveryPathLen),
				"method", textsafe.Truncate(safeLogMethod(tr.r.Method), maxRecoveryMethodLen),
				"stack", textsafe.Truncate(string(tr.childStack), maxRecoveryStackLen),
			)
		}
	}()
	return true
}
