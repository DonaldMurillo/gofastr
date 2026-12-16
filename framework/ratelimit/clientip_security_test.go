package ratelimit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// Behind an appending proxy the leftmost X-Forwarded-For entry is whatever
// the client sent. ClientIP feeds the auth login and register limiters, so
// keying on it let one client rotate a fresh budget per request.

func xffRequest(peer string, xff ...string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.RemoteAddr = peer
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

func TestClientIPIgnoresClientXFFPrefix(t *testing.T) {
	r := trustingProxies(xffRequest("10.0.0.1:5555", "198.51.100.1, 203.0.113.7"), "10.0.0.1")
	if got := ClientIP(r); got != "203.0.113.7" {
		t.Fatalf("ClientIP = %q, want the hop the proxy wrote, 203.0.113.7", got)
	}
}

func trustingProxies(r *http.Request, entries ...string) *http.Request {
	return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(entries)))
}

// A peer that is not a trusted proxy cannot name its own rate-limit key:
// every X-Forwarded-For it makes up still counts against its address.
func TestClientIPIgnoresXFFFromUntrustedPeer(t *testing.T) {
	for _, r := range []*http.Request{
		xffRequest("203.0.113.5:1", "1.2.3.4"),
		trustingProxies(xffRequest("203.0.113.5:1", "1.2.3.4"), "10.0.0.0/8"),
	} {
		if got := ClientIP(r); got != "203.0.113.5" {
			t.Fatalf("ClientIP = %q, want the untrusted peer 203.0.113.5", got)
		}
	}
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	h := rl.MiddlewareByKey(func(r *http.Request) string {
		return IPKey(ClientIP(r))
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	allowed := 0
	for i := 1; i <= 10; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, xffRequest("203.0.113.5:1", fmt.Sprintf("1.2.3.%d", i)))
		if rec.Code == http.StatusOK {
			allowed++
		}
	}
	if allowed > 2 {
		t.Fatalf("SECURITY: rotating X-Forwarded-For from an untrusted peer got %d of 10 through, cap 2", allowed)
	}
}

func TestLimiterAppendedXFFRotationCapped(t *testing.T) {
	rl := NewLimiter(Config{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute, TrustForwardedFor: true})
	h := rl.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	allowed := 0
	for i := 1; i <= 10; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, xffRequest("10.0.0.1:5555", fmt.Sprintf("198.51.100.%d, 203.0.113.7", i)))
		if rec.Code == http.StatusOK {
			allowed++
		}
	}
	if allowed > 2 {
		t.Fatalf("rotating the XFF prefix got %d of 10 through, cap 2", allowed)
	}
}

// With TrustedProxies set, inner tiers are skipped and only a listed peer
// may speak for the header at all.
func TestLimiterClientIPSkipsTrustedTiers(t *testing.T) {
	rl := NewLimiter(Config{TrustForwardedFor: true, TrustedProxies: []string{"10.0.0.0/8"}})
	r := xffRequest("10.0.0.1:5555", "198.51.100.1, 203.0.113.7, 10.2.3.4")
	if got := rl.ClientIP(r); got != "203.0.113.7" {
		t.Fatalf("Limiter.ClientIP = %q, want 203.0.113.7", got)
	}
	direct := xffRequest("203.0.113.50:1234", "198.51.100.1")
	if got := rl.ClientIP(direct); got != "203.0.113.50" {
		t.Fatalf("untrusted peer spoke for XFF: got %q, want the peer", got)
	}
}
