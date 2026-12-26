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
	"github.com/DonaldMurillo/gofastr/internal/httpwrite"
)

type precompressedFlateWriter = httpwrite.PrecompressedFlateWriter

type timeoutPreFlateSeg struct {
	offset     int
	flateBytes []byte
	rawCRC     uint32
	raw        string
}

type timeoutWriter struct {
	w http.ResponseWriter

	mu          sync.Mutex
	h           http.Header
	body        *bytes.Buffer
	pregz       []timeoutPreFlateSeg
	wroteHeader bool
	code        int
	streaming   bool
	hijacking   bool
	hijackDone  *sync.Cond
	timedOut    bool
	returned    bool
}

var timeoutBodies = sync.Pool{New: func() any { return new(bytes.Buffer) }}

const maxPooledBody = 1 << 20

var errWriteAfterReturn = errors.New("timeout middleware: write after the handler returned")

func newTimeoutWriter(w http.ResponseWriter) *timeoutWriter {
	return &timeoutWriter{
		w:    w,
		h:    w.Header().Clone(),
		body: timeoutBodies.Get().(*bytes.Buffer),
		code: http.StatusOK,
	}
}

func (tw *timeoutWriter) release() {
	tw.mu.Lock()
	tw.freeBodyLocked()
	tw.pregz = nil
	tw.returned = true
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

func poolableBody(b *bytes.Buffer) bool { return b.Cap() <= maxPooledBody }

func (tw *timeoutWriter) Header() http.Header { return tw.h }

func (tw *timeoutWriter) Unwrap() http.ResponseWriter { return tw.w }

// HintBodySize pre-sizes tw.body once to the expected response length (up to
// maxPooledBody) before the first write, avoiding bytes.Buffer power-of-two
// doubling overhead on large HTML pages.
func (tw *timeoutWriter) HintBodySize(n int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut || tw.returned || tw.streaming || tw.body == nil || tw.body.Len() > 0 || n <= 0 {
		return
	}
	if n > maxPooledBody {
		n = maxPooledBody
	}
	if tw.body.Cap() < n {
		tw.body = bytes.NewBuffer(make([]byte, 0, n))
	}
}

func (tw *timeoutWriter) WriteHeader(code int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut || tw.returned || tw.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		return
	}
	tw.wroteHeader = true
	tw.code = code
	if tw.streaming {
		tw.copyHeadersToUnderlyingLocked()
		tw.w.WriteHeader(code)
	}
}

func (tw *timeoutWriter) Write(p []byte) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if tw.returned {
		return 0, errWriteAfterReturn
	}
	if !tw.wroteHeader {
		tw.wroteHeader = true
	}
	if tw.streaming {
		return tw.w.Write(p)
	}
	return tw.body.Write(p)
}

func (tw *timeoutWriter) WriteString(s string) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if tw.returned {
		return 0, errWriteAfterReturn
	}
	if !tw.wroteHeader {
		tw.wroteHeader = true
	}
	if tw.streaming {
		return io.WriteString(tw.w, s)
	}
	return tw.body.WriteString(s)
}

func (tw *timeoutWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if tw.returned {
		return 0, errWriteAfterReturn
	}
	if !tw.wroteHeader {
		tw.wroteHeader = true
	}
	if tw.streaming {
		return writePreFlateOrRaw(tw.w, flateBytes, rawCRC, raw)
	}
	if len(flateBytes) == 0 {
		return tw.body.WriteString(raw)
	}
	tw.pregz = append(tw.pregz, timeoutPreFlateSeg{
		offset:     tw.body.Len(),
		flateBytes: flateBytes,
		rawCRC:     rawCRC,
		raw:        raw,
	})
	return len(raw), nil
}

func writePreFlateOrRaw(w http.ResponseWriter, flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	return httpwrite.WritePrecompressedDeflate(w, flateBytes, rawCRC, raw)
}

func (tw *timeoutWriter) Flush() { _ = tw.FlushError() }

func (tw *timeoutWriter) FlushError() error {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return http.ErrHandlerTimeout
	}
	if tw.returned {
		return errWriteAfterReturn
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
	pos := 0
	var writeErr error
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

	mu   sync.Mutex
	done chan struct{}
	err  error
}

func newTimeoutCtx(parent context.Context) *timeoutCtx {
	return &timeoutCtx{parent: parent, done: make(chan struct{})}
}

func (c *timeoutCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *timeoutCtx) Done() <-chan struct{}       { return c.done }
func (c *timeoutCtx) Value(key any) any           { return c.parent.Value(key) }

func (c *timeoutCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *timeoutCtx) cancel(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	close(c.done)
}

// RouteTimeout is the router's per-route timeout for a request: Budget > 0 replaces the Timeout duration, Budget <= 0 exempts the request; Method and Pattern name the route in the timeout log.
type RouteTimeout struct {
	Method  string
	Pattern string
	Budget  time.Duration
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
	select {
	case <-done:
		return finishedAt.Before(deadline)
	default:
		return false
	}
}

const (
	maxIdleTimeoutWorkers = 4
	timeoutWorkerIdleTTL  = 500 * time.Millisecond
)

type timeoutJob struct {
	next       http.Handler
	tw         *timeoutWriter
	r          *http.Request
	ctx        *timeoutCtx
	done       chan struct{}
	childPanic *any
	childStack *[]byte
	finishedAt *time.Time
}

var (
	timeoutWorkCh      = make(chan timeoutJob)
	timeoutIdleWorkers atomic.Int32
)

func dispatchTimeoutJob(job timeoutJob) {
	select {
	case timeoutWorkCh <- job:
	default:
		go timeoutWorkerLoop(job)
	}
}

func timeoutWorkerLoop(job timeoutJob) {
	runTimeoutJob(job)
	if timeoutIdleWorkers.Add(1) > maxIdleTimeoutWorkers {
		timeoutIdleWorkers.Add(-1)
		return
	}
	timer := time.NewTimer(timeoutWorkerIdleTTL)
	defer timer.Stop()
	for {
		select {
		case nextJob := <-timeoutWorkCh:
			timeoutIdleWorkers.Add(-1)
			timer.Stop()
			runTimeoutJob(nextJob)
			if timeoutIdleWorkers.Add(1) > maxIdleTimeoutWorkers {
				timeoutIdleWorkers.Add(-1)
				return
			}
			timer.Reset(timeoutWorkerIdleTTL)
		case <-timer.C:
			timeoutIdleWorkers.Add(-1)
			return
		}
	}
}

func runTimeoutJob(job timeoutJob) {
	defer func() {
		if v := recover(); v != nil {
			*job.childPanic = v
			if v != http.ErrAbortHandler {
				*job.childStack = debug.Stack()
			}
		}
		*job.finishedAt = time.Now()
		close(job.done)
	}()
	job.next.ServeHTTP(job.tw, job.r.WithContext(job.ctx))
}

// Timeout returns middleware that answers 504 when the handler has not finished within d (or the route's RouteTimeout); zero or less means no deadline, and a response that flushed or hijacked is no longer bound by it.
func Timeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			effective, rt, hasRoute := resolveTimeoutBudget(r.Context(), d)
			if effective <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			serveWithTimeout(next, w, r, effective, rt, hasRoute)
		})
	}
}

func resolveTimeoutBudget(ctx context.Context, d time.Duration) (time.Duration, RouteTimeout, bool) {
	rt, hasRoute := RouteTimeoutFromContext(ctx)
	if hasRoute {
		if rt.Budget <= 0 {
			return 0, rt, true
		}
		return rt.Budget, rt, true
	}
	return d, RouteTimeout{}, false
}

type timeoutRun struct {
	w          http.ResponseWriter
	r          *http.Request
	tw         *timeoutWriter
	ctx        *timeoutCtx
	done       chan struct{}
	childPanic any
	childStack []byte
	finishedAt time.Time
}

func serveWithTimeout(next http.Handler, w http.ResponseWriter, r *http.Request, effective time.Duration, rt RouteTimeout, hasRoute bool) {
	ctx := newTimeoutCtx(r.Context())
	defer ctx.cancel(context.Canceled)
	stop := context.AfterFunc(r.Context(), func() {
		ctx.cancel(r.Context().Err())
	})
	defer stop()

	deadline := time.Now().Add(effective)
	timer := time.NewTimer(effective)
	defer timer.Stop()

	run := &timeoutRun{
		w:    w,
		r:    r,
		tw:   newTimeoutWriter(w),
		ctx:  ctx,
		done: make(chan struct{}),
	}
	dispatchTimeoutJob(timeoutJob{
		next:       next,
		tw:         run.tw,
		r:          r,
		ctx:        ctx,
		done:       run.done,
		childPanic: &run.childPanic,
		childStack: &run.childStack,
		finishedAt: &run.finishedAt,
	})

	select {
	case <-run.done:
		run.finishCompleted(deadline)
	case <-r.Context().Done():
		run.abandon(r.Context().Err())
	case <-timer.C:
		run.handleTimerFired(deadline, effective, rt, hasRoute)
	}
}

func (tr *timeoutRun) finishCompleted(deadline time.Time) {
	if tr.childPanic != nil {
		tr.tw.release()
		panic(tr.tw.reraise(tr.childPanic, tr.childStack))
	}
	if !tr.finishedAt.Before(deadline) {
		tr.abandon(context.DeadlineExceeded)
		return
	}
	tr.tw.finish()
}

func (tr *timeoutRun) handleTimerFired(deadline time.Time, effective time.Duration, rt RouteTimeout, hasRoute bool) {
	if handlerBeatTheDeadline(tr.done, &tr.finishedAt, deadline) {
		if tr.childPanic != nil {
			tr.tw.release()
			panic(tr.tw.reraise(tr.childPanic, tr.childStack))
		}
		tr.tw.finish()
		return
	}
	if !tr.abandon(context.DeadlineExceeded) {
		return
	}
	logRequestTimeout(tr.r, effective, rt, hasRoute)
}

func (tr *timeoutRun) abandon(cause error) bool {
	if !tr.tw.expire() {
		<-tr.done
		tr.tw.release()
		if tr.childPanic != nil {
			panic(tr.tw.reraise(tr.childPanic, tr.childStack))
		}
		return false
	}
	tr.ctx.cancel(cause)
	i18n.HTTPError(tr.w, tr.r, http.StatusGatewayTimeout, i18n.StatusPhrase(http.StatusGatewayTimeout))
	go tr.reapAbandoned()
	return true
}

func (tr *timeoutRun) reapAbandoned() {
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
}

func logRequestTimeout(r *http.Request, effective time.Duration, rt RouteTimeout, hasRoute bool) {
	attrs := []any{
		"method", textsafe.Truncate(safeLogMethod(r.Method), maxRecoveryMethodLen),
		"path", textsafe.Truncate(safeLogPath(r.URL.Path), maxRecoveryPathLen),
		"timeout", effective,
	}
	if hasRoute && rt.Pattern != "" {
		attrs = append(attrs, "pattern", rt.Pattern)
	}
	slog.Warn("request timeout", attrs...)
}
