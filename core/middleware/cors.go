package middleware

import (
	"bufio"
	"cmp"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"golang.org/x/net/http/httpguts"
)

// CORSConfig holds configuration for the CORS middleware.
type CORSConfig struct {

	// AllowedOrigins lists the exact origins allowed, or "*" for all; empty denies every origin.
	AllowedOrigins []string
	// AllowedMethods defaults to GET, POST, PUT, DELETE, PATCH, OPTIONS.
	AllowedMethods []string
	// AllowedHeaders is the list of allowed request headers.
	AllowedHeaders []string

	// AllowAnyHeader answers an allowed origin's preflight with the well-formed header names it asked for, at most 64.
	AllowAnyHeader bool
	// AllowAnyMethod answers an allowed origin's preflight with the method token it asked for.
	AllowAnyMethod bool
}

type corsPolicy struct {
	methods, headers                         string
	allowAll, allowAnyMethod, allowAnyHeader bool
	origins                                  map[string]bool
}

func compileCORSPolicy(cfg CORSConfig) corsPolicy {
	p := corsPolicy{
		methods: "GET, POST, PUT, DELETE, PATCH, OPTIONS", headers: "Content-Type, Authorization",
		allowAnyMethod: cfg.AllowAnyMethod, allowAnyHeader: cfg.AllowAnyHeader,
		origins: make(map[string]bool, len(cfg.AllowedOrigins)),
	}
	if len(cfg.AllowedMethods) > 0 {
		p.methods = strings.Join(sanitizeCORSTokens(cfg.AllowedMethods), ", ")
	}
	if len(cfg.AllowedHeaders) > 0 {
		p.headers = strings.Join(sanitizeCORSTokens(cfg.AllowedHeaders), ", ")
	}
	for _, o := range cfg.AllowedOrigins {
		if o == "*" {
			p.allowAll = true
		}
		p.origins[o] = true
	}
	return p
}

func (p *corsPolicy) apply(w http.ResponseWriter, r *http.Request, origin string) bool {
	allowed := p.allowAll
	if p.allowAll {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else {
		w.Header().Add("Vary", "Origin")
		if origin != "" && p.origins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			allowed = true
		}
	}
	if !allowed {
		return false
	}
	m, h := p.methods, p.headers
	if p.allowAnyMethod {
		w.Header().Add("Vary", "Access-Control-Request-Method")
		m = cmp.Or(requestedMethod(r), m)
	}
	if p.allowAnyHeader {
		w.Header().Add("Vary", "Access-Control-Request-Headers")
		h = cmp.Or(requestedHeaders(r), h)
	}
	w.Header().Set("Access-Control-Allow-Methods", m)
	w.Header().Set("Access-Control-Allow-Headers", h)
	return true
}

// CORS returns middleware that adds CORS headers for an allowed origin and handles preflight requests.
func CORS(cfg CORSConfig) Middleware {
	p := compileCORSPolicy(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			allowed := p.apply(w, r, origin)
			if r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != "" {
				if !allowed {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			sw := stripCredsWriter{w}
			defer sw.stripCredentialsForWildcard()
			next.ServeHTTP(sw, r)
		})
	}
}

type stripCredsWriter struct{ http.ResponseWriter }

func (s stripCredsWriter) stripCredentialsForWildcard() {
	if s.ResponseWriter.Header().Get("Access-Control-Allow-Origin") == "*" {
		s.ResponseWriter.Header().Del("Access-Control-Allow-Credentials")
	}
}
func (s stripCredsWriter) WriteHeader(code int) {
	s.stripCredentialsForWildcard()
	s.ResponseWriter.WriteHeader(code)
}
func (s stripCredsWriter) Write(b []byte) (int, error) {
	s.stripCredentialsForWildcard()
	return s.ResponseWriter.Write(b)
}
func (s stripCredsWriter) WriteString(str string) (int, error) {
	s.stripCredentialsForWildcard()
	return io.WriteString(s.ResponseWriter, str)
}
func (s stripCredsWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	s.stripCredentialsForWildcard()
	return writePreFlateOrRaw(s.ResponseWriter, flateBytes, rawCRC, raw)
}
func (s stripCredsWriter) ReadFrom(src io.Reader) (int64, error) {
	s.stripCredentialsForWildcard()
	return io.Copy(s.ResponseWriter, src)
}
func (s stripCredsWriter) Flush() { _ = s.FlushError() }
func (s stripCredsWriter) FlushError() error {
	s.stripCredentialsForWildcard()
	return http.NewResponseController(s.ResponseWriter).Flush()
}
func (s stripCredsWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return hijackUnderlying(s.ResponseWriter, errNoHijacker)
}
func (s stripCredsWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

const maxEchoedHeaders = 64

func requestedHeaders(r *http.Request) string {
	var out []string
	seen := map[string]bool{}
	for _, line := range r.Header.Values("Access-Control-Request-Headers") {
		for name := range strings.SplitSeq(line, ",") {
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" || seen[name] || !httpguts.ValidHeaderFieldName(name) {
				continue
			}
			seen[name] = true
			out = append(out, name)
			if len(out) == maxEchoedHeaders {
				return strings.Join(out, ", ")
			}
		}
	}
	return strings.Join(out, ", ")
}

func requestedMethod(r *http.Request) string {
	if m := strings.TrimSpace(r.Header.Get("Access-Control-Request-Method")); m != "" && httpguts.ValidHeaderFieldName(m) {
		return m
	}
	return ""
}

func sanitizeCORSTokens(in []string) []string {
	out := make([]string, 0, len(in))
	for _, t := range in {
		if clean := strings.TrimSpace(textsafe.SanitizeControlBytes(t)); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}
