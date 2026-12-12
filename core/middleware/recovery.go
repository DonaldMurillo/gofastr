package middleware

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/panicstack"
)

const (
	maxRecoveryPanicLen  = 4 << 10
	maxRecoveryStackLen  = 64 << 10
	maxRecoveryPathLen   = 2 << 10
	maxRecoveryMethodLen = 1 << 5
)

// RecoveryFn returns middleware that logs a panic, bounded and scrubbed, through getLogger (slog.Default when it or its result is nil) and answers 500, or cuts the connection when the response already started.
func RecoveryFn(getLogger func() *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &recoveryWriter{statusRecorder: statusRecorder{ResponseWriter: w}}
			spanSlot := &recoverySpanSlot{}
			r = r.WithContext(context.WithValue(r.Context(), recoverySpanSlotKey{}, spanSlot))
			defer func() {
				if err := recover(); err != nil {
					if err == http.ErrAbortHandler {
						panic(err)
					}
					err, stack, cut := unwrapPanic(err)
					logRecoveredHTTPPanic(spanSlot.ctx(r.Context()), r, getLogger, err, stack)
					if cut || rw.started() {
						panic(http.ErrAbortHandler)
					}
					writeRecovery500(w, r)
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

type recoverySpanSlotKey struct{}

type recoverySpanSlot struct {
	mu  sync.Mutex
	val context.Context
}

func (s *recoverySpanSlot) set(ctx context.Context) {
	s.mu.Lock()
	s.val = ctx
	s.mu.Unlock()
}

func (s *recoverySpanSlot) ctx(fallback context.Context) context.Context {
	s.mu.Lock()
	c := s.val
	s.mu.Unlock()
	if c != nil {
		return c
	}
	return fallback
}

func noteRecoverySpanContext(ctx context.Context) {
	if s, ok := ctx.Value(recoverySpanSlotKey{}).(*recoverySpanSlot); ok && s != nil {
		s.set(ctx)
	}
}

func resolveRecoveryLogger(getLogger func() *slog.Logger) *slog.Logger {
	if getLogger != nil {
		if l := getLogger(); l != nil {
			return l
		}
	}
	return slog.Default()
}

func logRecoveredHTTPPanic(ctx context.Context, r *http.Request, getLogger func() *slog.Logger, err any, stack []byte) {
	if stack == nil {
		stack = debug.Stack()
	}
	resolveRecoveryLogger(getLogger).ErrorContext(ctx, "panic recovered",
		"error", textsafe.Truncate(textsafe.ScrubControlBytes(fmt.Sprint(err)), maxRecoveryPanicLen),
		"panic_type", fmt.Sprintf("%T", err),
		"path", textsafe.Truncate(safeLogPath(r.URL.Path), maxRecoveryPathLen),
		"method", textsafe.Truncate(safeLogMethod(r.Method), maxRecoveryMethodLen),
		"stack", textsafe.Truncate(panicstack.Origin(string(stack)), maxRecoveryStackLen),
	)
}

func writeRecovery500(w http.ResponseWriter, r *http.Request) {
	prepareErrorHeaders(w.Header())
	i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
}

func prepareErrorHeaders(h http.Header) {
	for _, k := range recoveryDroppedHeaders {
		h.Del(k)
	}
	h.Set("Cache-Control", "no-store")
}

var recoveryDroppedHeaders = [...]string{
	"Content-Encoding", "Content-Length", "Content-Type", "ETag", "Last-Modified",
	"Content-Range", "Accept-Ranges", "Content-Disposition",
}

func unwrapPanic(v any) (val any, stack []byte, cut bool) {
	for {
		switch p := v.(type) {
		case handlerPanic:
			v = p.v
			if stack == nil {
				stack = p.stack
			}
		case abortedStream:
			v, cut = p.v, true
		default:
			return v, stack, cut
		}
	}
}

type recoveryWriter struct {
	statusRecorder
	hijacked bool
}

func (w *recoveryWriter) started() bool { return w.wroteHeader || w.hijacked }

func (w *recoveryWriter) FlushError() error {
	w.latchImplicit()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *recoveryWriter) Flush() { _ = w.FlushError() }

func (w *recoveryWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, brw, err
}

func (w *recoveryWriter) ReadFrom(src io.Reader) (int64, error) {
	w.latchImplicit()
	return io.Copy(w.ResponseWriter, src)
}

func (w *recoveryWriter) Push(target string, opts *http.PushOptions) error {
	if pu, ok := w.ResponseWriter.(http.Pusher); ok {
		return pu.Push(target, opts)
	}
	return http.ErrNotSupported
}

// Recovery is RecoveryFn(nil).
func Recovery() Middleware {
	return RecoveryFn(nil)
}
