package telemetry

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/httpwrite"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

const seenVisitorCookie = "gf_seen"

// detectRelease returns Config.Release or falls back to Go build info vcs.revision.
func detectRelease(configured string) string {
	if configured != "" {
		return configured
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:min(len(s.Value), 8)]
		}
	}
	return ""
}

// visitorMiddleware observes unique/new/affected users without persisting any
// raw user ID, email, IP, or session token.
func (p *Plugin) visitorMiddleware() middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p.serveVisitor(next, w, r)
		})
	}
}

func (p *Plugin) serveVisitor(next http.Handler, w http.ResponseWriter, r *http.Request) {
	vt := p.visitors.Load()
	if vt == nil || p.cfg.NoVisitorTracking || p.isQuietOrPoll(r.URL.Path, r) {
		next.ServeHTTP(w, r)
		return
	}
	ctx, getUser := handler.TrackUser(r.Context())
	arrival := isArrival(r)
	newBrowser := p.maybeSetSeenCookie(w, r, arrival)

	sw := &visitorStatusWriter{ResponseWriter: w, status: http.StatusOK}
	panicked := true
	defer func() {
		p.finishVisitor(vt, r, getUser(), sw.status, panicked, newBrowser, arrival)
	}()
	next.ServeHTTP(sw, r.WithContext(ctx))
	panicked = false
}

func (p *Plugin) finishVisitor(vt *itel.VisitorTracker, r *http.Request, u any, status int, panicked, newBrowser, arrival bool) {
	now := time.Now().UTC()
	failed := panicked || status >= 500
	if panicked && status < 500 {
		status = http.StatusInternalServerError
	}
	ev := itel.VisitorEvent{
		At:         now,
		Failed:     failed,
		Route:      r.Pattern,
		NewBrowser: newBrowser,
		Arrival:    arrival,
	}
	if !identifyVisitor(vt, r, u, now, &ev) {
		return
	}
	span := oteltrace.SpanFromContext(r.Context())
	if span.IsRecording() && span.SpanContext().IsValid() {
		sc := span.SpanContext()
		vt.BindTrace(sc.TraceID().String(), sc.SpanID().String(), ev.Kind, ev.Hash1)
	} else if failed && ev.Route != "" {
		ev.IssueID = itel.IssueID(itel.TraceSummary{
			Route:  ev.Route,
			Status: status,
			Err:    http.StatusText(status),
		})
	}
	vt.Observe(ev)
}

// maybeSetSeenCookie sets the opt-in stateless 1-bit boolean cookie
// ("gf_seen=1") when Config.VisitorCookie is true. When VisitorCookie is false
// (the default), no cookie is set so cached responses stay cookieless and new
// anonymous browsers fall back to Sec-Fetch-Site document arrivals.
func (p *Plugin) maybeSetSeenCookie(w http.ResponseWriter, r *http.Request, arrival bool) bool {
	if isLikelyBot(r.UserAgent()) {
		return false
	}
	if !p.cfg.VisitorCookie {
		return arrival
	}
	if !isHTMLGet(r) {
		return false
	}
	if c, err := r.Cookie(seenVisitorCookie); err == nil && c.Value == "1" {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     seenVisitorCookie,
		Value:    "1",
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   handler.IsHTTPS(r),
	})
	return true
}

func isHTMLGet(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html") || r.Header.Get("Sec-Fetch-Dest") == "document"
}

func identifyVisitor(vt *itel.VisitorTracker, r *http.Request, u any, now time.Time, ev *itel.VisitorEvent) bool {
	if id := extractUserID(u); id != "" {
		if isServicePrincipal(u) {
			ev.Kind = itel.VisitorService
		} else {
			ev.Kind = itel.VisitorAccount
		}
		ev.Hash1, ev.Hash2 = vt.HashAccount(id)
		return true
	}
	if isLikelyBot(r.UserAgent()) {
		return false
	}
	// Ephemeral RAM-only daily hash for same-day anonymous distinct count;
	// raw IP/UA is never written to disk and the key rotates at UTC midnight.
	fp := ratelimit.ClientIP(r) + "|" + r.UserAgent()
	ev.Hash1, ev.Hash2 = vt.HashAnonymous(now, fp)
	return true
}

func (p *Plugin) isQuietOrPoll(path string, r *http.Request) bool {
	for _, prefix := range p.quiet {
		if itel.Under(path, prefix) {
			return true
		}
	}
	// Exclude internal polling fragments so idle open tabs do not inflate Active Users.
	for _, frag := range []string{"/_rows/", "/_part/", "/_metric/", "/_count/", "/_card/", "/healthz", "/readyz"} {
		if strings.Contains(path, frag) {
			return true
		}
	}
	if r.Header.Get("X-Gofastr-Poll") != "" {
		return true
	}
	return false
}

func isArrival(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if r.Header.Get("Sec-Fetch-Mode") != "navigate" {
		return false
	}
	//gofastr:allow(GOFASTR1411) arrival analytics classifies cross-site/same-site/none vs same-origin and absent, not a CSRF check
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	return site == "cross-site" || site == "same-site" || site == "none"
}

func extractUserID(u any) string {
	switch x := u.(type) {
	case interface{ GetID() string }:
		return x.GetID()
	case string:
		return x
	}
	return ""
}

func isServicePrincipal(u any) bool {
	if s, ok := u.(interface{ IsServiceAccount() bool }); ok {
		return s.IsServiceAccount()
	}
	return false
}

func isLikelyBot(ua string) bool {
	if ua == "" {
		return false
	}
	l := strings.ToLower(ua)
	for _, sig := range []string{"bot/", "spider", "crawler", "uptimerobot", "pingdom", "healthcheck", "kube-probe"} {
		if strings.Contains(l, sig) {
			return true
		}
	}
	return false
}

type visitorStatusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *visitorStatusWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.ResponseWriter.WriteHeader(code)
	w.status = code
	w.wroteHeader = true
}

func (w *visitorStatusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(b)
}

func (w *visitorStatusWriter) WriteString(s string) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return io.WriteString(w.ResponseWriter, s)
}

func (w *visitorStatusWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return httpwrite.WritePrecompressedDeflate(w.ResponseWriter, flateBytes, rawCRC, raw)
}

func (w *visitorStatusWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.wroteHeader {
		return io.Copy(w.ResponseWriter, src)
	}
	// Probe up to 512 bytes (http.DetectContentType's sniff window) so copying
	// without an explicit Content-Type preserves net/http content-type sniffing
	// while an empty reader still avoids latching an implicit 200 status.
	var probe [512]byte
	for {
		n, rerr := src.Read(probe[:])
		written, werr := writeProbeBytes(w, probe[:n])
		if werr != nil {
			return written, werr
		}
		if rerr != nil {
			return written, ignoreEOF(rerr)
		}
		if n > 0 {
			copied, err := io.Copy(w.ResponseWriter, src)
			return written + copied, err
		}
	}
}

func writeProbeBytes(w io.Writer, b []byte) (int64, error) {
	if len(b) == 0 {
		return 0, nil
	}
	n, err := w.Write(b)
	if err != nil {
		return int64(n), err
	}
	if n != len(b) {
		return int64(n), io.ErrShortWrite
	}
	return int64(n), nil
}

func ignoreEOF(err error) error {
	if err == io.EOF {
		return nil
	}
	return err
}

func (w *visitorStatusWriter) Flush() { _ = w.FlushError() }

func (w *visitorStatusWriter) FlushError() error {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *visitorStatusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (w *visitorStatusWriter) Push(target string, opts *http.PushOptions) error {
	if pu, ok := w.ResponseWriter.(http.Pusher); ok {
		return pu.Push(target, opts)
	}
	return http.ErrNotSupported
}

func (w *visitorStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
