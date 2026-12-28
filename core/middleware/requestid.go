package middleware

import (
	"context"
	"net/http"
	"strings"
	"uuid"
)

type requestIDKey struct{}

const (
	// HeaderRequestID is the HTTP header used to convey the request ID.
	HeaderRequestID = "X-Request-ID"
	// MaxRequestIDLen caps a client-supplied X-Request-ID; a longer one is replaced.
	MaxRequestIDLen = 128
)

// GetRequestID returns the request ID in ctx, or "" when there is none.
func GetRequestID(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey{}).(string)
	return v
}

func validRequestID(s string) bool {
	if s == "" || len(s) > MaxRequestIDLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.", c) >= 0) {
			return false
		}
	}
	return true
}

// RequestID returns middleware that reuses a well-formed X-Request-ID (at most MaxRequestIDLen of [A-Za-z0-9._-]) or generates a UUID v4, and echoes it on the response.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(HeaderRequestID)
			if !validRequestID(id) {
				id = uuid.NewV4().String()
			}
			w.Header().Set(HeaderRequestID, id)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
		})
	}
}
