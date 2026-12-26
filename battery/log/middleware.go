package log

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/httpwrite"
)

const (
	maxStackLen = 64 << 10
	maxPathLen  = 2 << 10
)

func accessMiddleware(logger *slog.Logger, trustXFF bool) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			method := textsafe.ScrubControlBytes(r.Method)
			path := textsafe.Truncate(textsafe.ScrubControlBytes(r.URL.Path), maxPathLen)
			forwardedRaw := textsafe.Truncate(textsafe.ScrubControlBytes(strings.Join(r.Header.Values("X-Forwarded-For"), ", ")), maxPathLen)
			rw := &countingResponseWriter{ResponseWriter: w, status: http.StatusOK}
			defer func() {
				if isPanelRead(r.Context()) {
					return
				}
				logger.LogAttrs(r.Context(), slog.LevelInfo, "http.access",
					slog.String("method", method),
					slog.String("path", path),
					slog.Int("status", rw.status),
					slog.Int64("bytes", rw.bytes),
					slog.Int64("dur_ms", time.Since(start).Milliseconds()),
					slog.String("request_id", textsafe.ScrubControlBytes(middleware.GetRequestID(r.Context()))),
					slog.String("remote", textsafe.ScrubControlBytes(remoteAddr(r, trustXFF))),
					slog.String("forwarded_for", forwardedRaw),
				)
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// panelRead holds the *atomic.Bool that log_filter sets when the gofastr
// devtools panel, which reads this log every second, calls it.
type panelRead struct{}

// allowPanelReads lets log_filter keep a call of that panel out of the access
// log. The header alone hides nothing.
func allowPanelReads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Devtools") != "" {
			r = r.WithContext(context.WithValue(r.Context(), panelRead{}, new(atomic.Bool)))
		}
		next.ServeHTTP(w, r)
	})
}

func hiddenPanelRead(tool mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, params map[string]any) (any, error) {
		answer, err := tool(ctx, params)
		if read, ok := ctx.Value(panelRead{}).(*atomic.Bool); ok && err == nil {
			read.Store(true)
		}
		return answer, err
	}
}

func isPanelRead(ctx context.Context) bool {
	read, ok := ctx.Value(panelRead{}).(*atomic.Bool)
	return ok && read.Load()
}

func recoveryMiddleware(reporter ErrorReporter) middleware.Middleware {
	if reporter == nil {
		reporter = noopReporter{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &countingResponseWriter{ResponseWriter: w, status: http.StatusOK}
			defer func() {
				if v := recover(); v != nil {
					if v == http.ErrAbortHandler {
						panic(v)
					}
					reporter.Report(ErrorReport{
						Message:   "http.panic",
						Error:     textsafe.Recovered(v),
						Stack:     textsafe.Truncate(string(debug.Stack()), maxStackLen),
						Method:    textsafe.ScrubControlBytes(r.Method),
						Path:      textsafe.Truncate(textsafe.ScrubControlBytes(r.URL.Path), maxPathLen),
						Route:     textsafe.ScrubControlBytes(r.Pattern),
						RequestID: textsafe.ScrubControlBytes(middleware.GetRequestID(r.Context())),
						ctx:       r.Context(),
					})
					if rw.wroteHeader {
						panic(http.ErrAbortHandler)
					}
					i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

type countingResponseWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (rw *countingResponseWriter) WriteHeader(code int) {
	if rw.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		rw.ResponseWriter.WriteHeader(code)
		return
	}
	rw.ResponseWriter.WriteHeader(code)
	rw.status = code
	rw.wroteHeader = true
}

func (rw *countingResponseWriter) Write(b []byte) (int, error) {
	if !rw.wroteHeader {
		rw.wroteHeader = true
	}
	n, err := rw.ResponseWriter.Write(b)
	rw.bytes += int64(n)
	return n, err
}

func (rw *countingResponseWriter) WriteString(s string) (int, error) {
	if !rw.wroteHeader {
		rw.wroteHeader = true
	}
	n, err := io.WriteString(rw.ResponseWriter, s)
	rw.bytes += int64(n)
	return n, err
}

func (rw *countingResponseWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if !rw.wroteHeader {
		rw.wroteHeader = true
	}
	n, err := httpwrite.WritePrecompressedDeflate(rw.ResponseWriter, flateBytes, rawCRC, raw)
	rw.bytes += int64(n)
	return n, err
}

// ReadFrom keeps the connection's sendfile path: io.Copy and
// http.ServeContent use the writer's ReaderFrom when it has one, and
// embedding http.ResponseWriter does not promote it. An empty copy does not
// latch the implicit 200 status.
func (rw *countingResponseWriter) ReadFrom(src io.Reader) (int64, error) {
	if rw.wroteHeader {
		n, err := io.Copy(rw.ResponseWriter, src)
		rw.bytes += n
		return n, err
	}
	return rw.readFirstThenCopy(src)
}

func (rw *countingResponseWriter) readFirstThenCopy(src io.Reader) (int64, error) {
	// Probe up to 512 bytes (http.DetectContentType's sniff window) so copying
	// without an explicit Content-Type preserves net/http content-type sniffing
	// while an empty reader still avoids latching an implicit 200 status.
	var probe [512]byte
	for {
		n, rerr := src.Read(probe[:])
		if n > 0 {
			return rw.finishReadFrom(probe[:n], rerr, src)
		}
		if rerr == io.EOF {
			return 0, nil
		}
		if rerr != nil {
			return 0, rerr
		}
	}
}

func (rw *countingResponseWriter) finishReadFrom(head []byte, rerr error, src io.Reader) (int64, error) {
	wn, werr := rw.Write(head)
	if werr != nil {
		return int64(wn), werr
	}
	if wn != len(head) {
		return int64(wn), io.ErrShortWrite
	}
	if rerr == io.EOF {
		return int64(wn), nil
	}
	if rerr != nil {
		return int64(wn), rerr
	}
	copied, cerr := io.Copy(rw.ResponseWriter, src)
	rw.bytes += copied
	return int64(wn) + copied, cerr
}

func (rw *countingResponseWriter) Flush() { _ = rw.FlushError() }

func (rw *countingResponseWriter) FlushError() error {
	rw.wroteHeader = true
	return http.NewResponseController(rw.ResponseWriter).Flush()
}

// Hijack forwards to the underlying ResponseWriter's Hijacker if it has
// one.
func (rw *countingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

// Push forwards to the underlying ResponseWriter's Pusher if it has one.
func (rw *countingResponseWriter) Push(target string, opts *http.PushOptions) error {
	if pu, ok := rw.ResponseWriter.(http.Pusher); ok {
		return pu.Push(target, opts)
	}
	return http.ErrNotSupported
}

// Unwrap lets http.NewResponseController walk through this wrapper so
// per-write deadlines reach the real connection.
func (rw *countingResponseWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

func remoteAddr(r *http.Request, trustXFF bool) string {
	if trustXFF {
		if len(r.Header.Values("X-Forwarded-For")) > 0 {
			if ip, ok := clientip.Forwarded(r.Header, clientip.Proxies{}); ok {
				return ip.String()
			}
			return r.RemoteAddr
		}
		if ip := clientip.ParseHop(r.Header.Get("X-Real-IP")); ip != nil {
			return ip.String()
		}
	}
	return r.RemoteAddr
}
