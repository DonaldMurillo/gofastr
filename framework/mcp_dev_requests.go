package framework

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
)

const (
	devKeptRequests   = 200
	devKeptStatements = 40
	devStatementText  = 1 << 10
	devStackText      = 8 << 10
	devStackLines     = 24
)

// devStatement is every run of one SQL text within a request.
type devStatement struct {
	Query string  `json:"query"`
	Count int     `json:"count"`
	MS    float64 `json:"ms"`
	Error string  `json:"error,omitempty"`
}

// devSQL collects the statements of one request.
type devSQL struct {
	mu         sync.Mutex
	statements []devStatement
	total      int
	unlisted   int
}

func (s *devSQL) add(st tracing.Statement) {
	text := textsafe.Truncate(unindent(st.Query), devStatementText)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total++
	i := slices.IndexFunc(s.statements, func(d devStatement) bool { return d.Query == text })
	if i < 0 {
		if len(s.statements) == devKeptStatements {
			s.unlisted++
			return
		}
		i = len(s.statements)
		s.statements = append(s.statements, devStatement{Query: text})
	}
	d := &s.statements[i]
	d.Count++
	d.MS += millis(st.Duration)
	if st.Err != nil {
		d.Error = textsafe.Truncate(st.Err.Error(), devStatementText)
	}
}

func unindent(sql string) string {
	lines := strings.Split(strings.TrimSpace(sql), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Join(lines, "\n")
}

// topFrames keeps the frames nearest the panic; below them are the server's own.
func topFrames(stack string) string {
	lines := strings.SplitN(stack, "\n", devStackLines+1)
	return textsafe.Truncate(strings.Join(lines[:min(len(lines), devStackLines)], "\n"), devStackText)
}

func (s *devSQL) read() (statements []devStatement, total, unlisted int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.statements), s.total, s.unlisted
}

// devRequest is one request the app served.
type devRequest struct {
	ID       string         `json:"id"`
	At       string         `json:"at"`
	Method   string         `json:"method"`
	Path     string         `json:"path"`
	Route    string         `json:"route,omitempty"`
	Status   int            `json:"status"`
	MS       float64        `json:"ms"`
	SQLTotal int            `json:"sql_total"`
	SQL      []devStatement `json:"sql,omitempty"`
	Unlisted int            `json:"sql_not_listed,omitempty"`
	Panic    string         `json:"panic,omitempty"`
	Stack    string         `json:"stack,omitempty"`
}

// devRequestLog keeps the newest requests, oldest first.
type devRequestLog struct {
	mu   sync.Mutex
	kept []devRequest
}

func (l *devRequestLog) add(r devRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.kept) == devKeptRequests {
		l.kept = slices.Delete(l.kept, 0, 1)
	}
	l.kept = append(l.kept, r)
}

func (l *devRequestLog) byID(id string) (devRequest, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range slices.Backward(l.kept) {
		if r.ID == id {
			return r, true
		}
	}
	return devRequest{}, false
}

func (l *devRequestLog) newest(limit int, keep func(devRequest) bool) []devRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []devRequest{}
	for _, r := range slices.Backward(l.kept) {
		if len(out) == limit {
			break
		}
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

type devSQLKey struct{}

// middleware records every request it wraps, but for the ones the tools and the page's runtime make on their own.
func (l *devRequestLog) middleware() router.Middleware {
	observe := middleware.Observe(l.finished)
	return func(next http.Handler) http.Handler {
		observed := observe(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen := &devSQL{}
			ctx := tracing.WithStatements(context.WithValue(r.Context(), devSQLKey{}, seen), seen.add)
			observed.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (l *devRequestLog) finished(o middleware.Observation) {
	r := o.Request
	if plumbing(r.URL.Path) && o.Status < http.StatusBadRequest {
		return
	}
	out := devRequest{
		ID: cmp.Or(middleware.GetRequestID(r.Context()), r.Header.Get(middleware.HeaderRequestID)), At: o.Started.UTC().Format(time.RFC3339Nano),
		Method: r.Method, Path: shownPath(r.URL), Route: r.Pattern, Status: o.Status, MS: millis(o.Duration),
	}
	if seen, ok := r.Context().Value(devSQLKey{}).(*devSQL); ok {
		out.SQL, out.SQLTotal, out.Unlisted = seen.read()
	}
	if o.Panic != nil && o.Panic != http.ErrAbortHandler {
		out.Panic = textsafe.Recovered(o.Panic)
		out.Stack = topFrames(o.Stack)
	}
	l.add(out)
}

func plumbing(path string) bool {
	return path == "/mcp" || strings.HasPrefix(path, "/mcp/") || strings.HasPrefix(path, "/__gofastr/")
}

// shownPath is u's path and query with the values of secret-looking parameters left out.
func shownPath(u *url.URL) string {
	if u.RawQuery == "" {
		return u.EscapedPath()
	}
	query := u.Query()
	for name := range query {
		if isDefaultSensitiveField(name) {
			query[name] = []string{"hidden"}
		}
	}
	return u.EscapedPath() + "?" + query.Encode()
}

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
