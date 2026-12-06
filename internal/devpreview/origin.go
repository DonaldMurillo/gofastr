// Package devpreview defines the private hop from the CLI gateway to the app.
package devpreview

import (
	"crypto/subtle"
	"crypto/tls"
	"net"
	"net/http"
	"os"
)

const (
	OriginKeyEnv      = "GOFASTR_DEV_PREVIEW_ORIGIN_KEY"
	OriginKeyHeader   = "X-Gofastr-Preview-Origin"
	OriginReadyHeader = "X-Gofastr-Preview-Origin-Ready"
	ProbePath         = "/__gofastr/preview-origin"
)

// Origin preserves the app's middleware and represents preview requests as
// external HTTPS requests, with no forwarded client address or TLS identity.
// setupPending, when not nil, reports whether first-run setup still owns the app.
func Origin(next http.Handler, setupPending func() bool) http.Handler {
	key := os.Getenv(OriginKeyEnv)
	if key == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys := r.Header.Values(OriginKeyHeader)
		if len(keys) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if setupPending != nil && setupPending() || !net.ParseIP(host).IsLoopback() || len(keys) != 1 ||
			subtle.ConstantTimeCompare([]byte(keys[0]), []byte(key)) != 1 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set(OriginReadyHeader, "1")
		if r.Method == http.MethodGet && r.URL.Path == ProbePath {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		r.Header.Del(OriginKeyHeader)
		r.RemoteAddr = "192.0.2.1:0" // RFC 5737, a sentinel distinct from loopback.
		r.TLS = &tls.ConnectionState{}
		next.ServeHTTP(w, r)
	})
}
