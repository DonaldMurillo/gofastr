package retired

import (
	"bufio"
	"bytes"
	"context"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

const scanCap = 16 << 20

// Middleware scans every finite markup or JSON response through next for
// retired names, in a Go test binary or while devMode reports true.
func Middleware(devMode func() bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(armedKey{}) != nil || !armed(r.Context(), devMode) {
				next.ServeHTTP(w, r)
				return
			}
			tee := &teeWriter{ResponseWriter: w}
			r = r.WithContext(context.WithValue(r.Context(), armedKey{}, true))
			defer reportFindings(tee, r, devMode())
			next.ServeHTTP(reveal(tee), r)
		})
	}
}

type armedKey struct{}

func armed(ctx context.Context, devMode func() bool) bool {
	if d, ok := ctx.Value(productionScanKey{}).(*atomic.Bool); ok && d.Load() {
		return false
	}
	return testing.Testing() || devMode()
}

func reportFindings(tee *teeWriter, r *http.Request, dev bool) {
	if tee.hijacked || tee.buf.Len() == 0 {
		return
	}
	switch tee.kind {
	case kindMarkup, kindJSON:
	default:
		return
	}
	set := Current()
	if !set.nonEmpty {
		return
	}
	ctx := r.Context()
	reporter := renderdiag.HasRetiredReporter(ctx)
	for _, f := range set.checkBody(tee.kind, tee.buf.Bytes()) {
		if !reporter && dev && devDedupe(r.URL.Path, f) {
			continue
		}
		renderdiag.ReportRetired(ctx, f.Message())
	}
}

var devWarned sync.Map

type devWarnKey struct {
	path string
	kind string
	name string
}

func devDedupe(path string, f Finding) (skip bool) {
	key := devWarnKey{path: path, kind: f.Kind, name: f.Name}
	if _, loaded := devWarned.LoadOrStore(key, struct{}{}); loaded {
		return true
	}
	return false
}

type productionScanKey struct{}

// ProductionScan exempts requests through next from the scan until t
// ends. It panics outside a test binary.
func ProductionScan(t testing.TB, next http.Handler) http.Handler {
	t.Helper()
	active := renderdiag.TestExemption(t, "retired: ProductionScan")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), productionScanKey{}, active)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ProductionContext returns ctx carrying the ProductionScan exemption
// until t ends. It panics outside a test binary.
func ProductionContext(t testing.TB, ctx context.Context) context.Context {
	t.Helper()
	return context.WithValue(ctx, productionScanKey{}, renderdiag.TestExemption(t, "retired: ProductionContext"))
}

type bodyKind int

const (
	kindUndecided bodyKind = iota
	kindMarkup
	kindJSON
	kindSkip
)

func classify(contentType string) bodyKind {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return kindSkip
	}
	switch {
	case mt == "text/html", mt == "application/xhtml+xml", mt == "text/plain":
		return kindMarkup
	case mt == "application/json", strings.HasSuffix(mt, "+json"):
		return kindJSON
	}
	return kindSkip
}

type teeWriter struct {
	http.ResponseWriter
	buf      bytes.Buffer
	capped   bool
	kind     bodyKind
	hijacked bool
}

func (w *teeWriter) tee() *teeWriter { return w }

func (w *teeWriter) decide(first []byte) {
	if w.kind != kindUndecided {
		return
	}
	ct := w.Header().Get("Content-Type")
	if ct == "" {
		if first == nil {
			return
		}
		ct = http.DetectContentType(first)
	}
	w.kind = classify(ct)
}

func (w *teeWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.decide(nil)
	w.ResponseWriter.WriteHeader(code)
}

func (w *teeWriter) Write(p []byte) (int, error) {
	w.decide(p)
	if (w.kind == kindMarkup || w.kind == kindJSON) && !w.capped && !w.hijacked {
		if room := scanCap - w.buf.Len(); room > 0 {
			if len(p) > room {
				w.buf.Write(p[:room])
				w.capped = true
			} else {
				w.buf.Write(p)
			}
		} else {
			w.capped = true
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *teeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type teeFlusher struct{ t *teeWriter }

func (f teeFlusher) Flush() { _ = f.FlushError() }

func (f teeFlusher) FlushError() error {
	return http.NewResponseController(f.t.ResponseWriter).Flush()
}

type teeHijacker struct{ t *teeWriter }

func (h teeHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.t.hijacked = true
	return h.t.ResponseWriter.(http.Hijacker).Hijack()
}

func reveal(t *teeWriter) http.ResponseWriter {
	_, fl := t.ResponseWriter.(http.Flusher)
	_, hj := t.ResponseWriter.(http.Hijacker)
	switch {
	case fl && hj:
		return struct {
			*teeWriter
			teeFlusher
			teeHijacker
		}{t, teeFlusher{t}, teeHijacker{t}}
	case fl:
		return struct {
			*teeWriter
			teeFlusher
		}{t, teeFlusher{t}}
	case hj:
		return struct {
			*teeWriter
			teeHijacker
		}{t, teeHijacker{t}}
	}
	return t
}
