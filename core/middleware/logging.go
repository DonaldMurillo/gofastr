package middleware

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func resolveLogger(getLogger func() *slog.Logger) *slog.Logger {
	if getLogger != nil {
		if l := getLogger(); l != nil {
			return l
		}
	}
	return slog.Default()
}

func safeLogMethod(m string) string { return textsafe.ScrubControlBytes(m) }
func safeLogPath(p string) string   { return textsafe.ScrubControlBytes(p) }

func logHTTPRequest(getLogger func() *slog.Logger, r *http.Request, status int, dur time.Duration, extra ...any) {
	args := append([]any{
		"method", textsafe.Truncate(safeLogMethod(r.Method), maxRecoveryMethodLen),
		"path", textsafe.Truncate(safeLogPath(r.URL.Path), maxRecoveryPathLen),
		"status", status,
		"duration", dur.String(),
	}, extra...)
	resolveLogger(getLogger).Info("request", args...)
}

// LoggingFn returns middleware that logs each request through getLogger, called per request; slog.Default when it or its result is nil.
func LoggingFn(getLogger func() *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start, wrapped := time.Now(), wrapResponseWriter(w)
			next.ServeHTTP(reveal(wrapped), r)
			logHTTPRequest(getLogger, r, wrapped.status, time.Since(start))
		})
	}
}

// Logging is LoggingFn(nil).
func Logging() Middleware { return LoggingFn(nil) }

// LoggingWithWriter returns logging middleware that writes JSON to w, or uses slog.Default when w is nil.
func LoggingWithWriter(w io.Writer) Middleware {
	if w == nil {
		return LoggingFn(nil)
	}
	logger := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return LoggingFn(func() *slog.Logger { return logger })
}

// SampledLogging logs every request that errored (status >= 400) or took longer than slowThreshold, and one in sampleN of the rest; sampleN <= 1 logs all.
func SampledLogging(sampleN int, slowThreshold time.Duration) Middleware {
	return SampledLoggingFn(sampleN, slowThreshold, nil)
}

// SampledLoggingFn is SampledLogging with a logger source, as in LoggingFn.
func SampledLoggingFn(sampleN int, slowThreshold time.Duration, getLogger func() *slog.Logger) Middleware {
	if sampleN <= 1 {
		return LoggingFn(getLogger)
	}
	var counter atomic.Uint64
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start, wrapped := time.Now(), wrapResponseWriter(w)
			next.ServeHTTP(reveal(wrapped), r)
			dur := time.Since(start)
			if wrapped.status >= 400 || dur > slowThreshold {
				logHTTPRequest(getLogger, r, wrapped.status, dur, "sampled", false)
				return
			}
			if counter.Add(1)%uint64(sampleN) == 1 {
				logHTTPRequest(getLogger, r, wrapped.status, dur, "sampled", true)
			}
		})
	}
}

// DiscardLogging returns middleware that logs nothing.
func DiscardLogging() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) })
	}
}

type (
	responseWriter struct{ statusRecorder }
	flushWriter    struct{ *responseWriter }
	hijackWriter   struct{ *responseWriter }
	pushWriter     struct{ *responseWriter }
)

func (rw *responseWriter) ReadFrom(src io.Reader) (int64, error) {
	copied, err := io.Copy(rw.ResponseWriter, src)
	if copied > 0 {
		rw.latchImplicit()
	}
	return copied, err
}

func (f flushWriter) Flush() { _ = f.FlushError() }
func (f flushWriter) FlushError() error {
	f.responseWriter.latchImplicit()
	return http.NewResponseController(f.responseWriter.ResponseWriter).Flush()
}
func (h hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return hijackUnderlying(h.responseWriter.ResponseWriter, errNoHijacker)
}
func (p pushWriter) Push(target string, opts *http.PushOptions) error {
	return pushUnderlying(p.responseWriter.ResponseWriter, target, opts)
}

func wrapResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{statusRecorder{ResponseWriter: w, status: http.StatusOK}}
}

func reveal(rw *responseWriter) http.ResponseWriter {
	_, fl := rw.ResponseWriter.(http.Flusher)
	_, hj := rw.ResponseWriter.(http.Hijacker)
	_, pu := rw.ResponseWriter.(http.Pusher)
	switch {
	case fl && hj && pu:
		return struct {
			*responseWriter
			flushWriter
			hijackWriter
			pushWriter
		}{rw, flushWriter{rw}, hijackWriter{rw}, pushWriter{rw}}
	case fl && hj:
		return struct {
			*responseWriter
			flushWriter
			hijackWriter
		}{rw, flushWriter{rw}, hijackWriter{rw}}
	case fl:
		return struct {
			*responseWriter
			flushWriter
		}{rw, flushWriter{rw}}
	case hj:
		return struct {
			*responseWriter
			hijackWriter
		}{rw, hijackWriter{rw}}
	case pu:
		return struct {
			*responseWriter
			pushWriter
		}{rw, pushWriter{rw}}
	default:
		return rw
	}
}
