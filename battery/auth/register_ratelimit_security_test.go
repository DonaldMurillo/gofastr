package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

// Property: /auth/register must carry a default per-IP throttle like
// /auth/login does. Unthrottled registration is account-table flooding
// and (once an EmailSender is wired) an email-bombing primitive.
func TestRegisterRateLimitedByDefault(t *testing.T) {
	userStore := newMemoryUserStore()
	mgr := New(AuthConfig{JWTSecret: "k", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: userStore, AllowInMemoryStores: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)

	sawTooMany := false
	for i := range 60 {
		body, _ := json.Marshal(map[string]string{
			"email":    fmt.Sprintf("user%d@example.com", i),
			"password": "long-enough-password-123",
		})
		req := httptest.NewRequest(http.MethodPost, "/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.9:4444" // one IP hammering
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusTooManyRequests {
			sawTooMany = true
			break
		}
	}
	if !sawTooMany {
		t.Fatal("60 registrations from one IP never hit 429 — /auth/register has no default rate limit")
	}
}

// Property: cross-site posts are rejected BEFORE the limiter counts them.
// Otherwise a malicious page fires hidden cross-site posts from the
// victim's browser and locks the victim's own IP out of register/login.
func TestCrossSitePostsDontBurnRateBudget(t *testing.T) {
	userStore := newMemoryUserStore()
	mgr := New(AuthConfig{JWTSecret: "k", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: userStore, AllowInMemoryStores: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)

	for i := range 50 {
		vals := url.Values{"email": {"victim@example.com"}, "password": {"long-enough-password-123"}}
		req := httptest.NewRequest(http.MethodPost, "/auth/register", strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		req.Host = "app.example"
		req.RemoteAddr = "203.0.113.9:4444"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("cross-site post %d = %d, want 403", i, w.Code)
		}
	}

	// The victim's own registration from the same IP still goes through.
	body, _ := json.Marshal(map[string]string{"email": "victim@example.com", "password": "long-enough-password-123"})
	req := httptest.NewRequest(http.MethodPost, "/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:4444"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code == http.StatusTooManyRequests {
		t.Fatal("SECURITY: 403'd cross-site posts consumed the victim's per-IP rate budget")
	}
}

// A browser form submission that hits the per-IP limit gets the form-aware
// 303 error redirect, not a raw JSON 429 page.
func TestRegisterFormRateLimit303(t *testing.T) {
	userStore := newMemoryUserStore()
	mgr := New(AuthConfig{JWTSecret: "k", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: userStore, AllowInMemoryStores: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)

	sawRedirect := false
	for i := range 60 {
		vals := url.Values{"email": {fmt.Sprintf("user%d@example.com", i)}, "password": {"long-enough-password-123"}}
		req := httptest.NewRequest(http.MethodPost, "/auth/register", strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Referer", "http://app.example/signup")
		req.Host = "app.example"
		req.RemoteAddr = "203.0.113.7:4444"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("form register got raw 429 at attempt %d — want the 303 error redirect", i)
		}
		if w.Code == http.StatusSeeOther && strings.Contains(w.Header().Get("Location"), "error=rate_limit") {
			sawRedirect = true
			break
		}
	}
	if !sawRedirect {
		t.Fatal("60 form registrations never produced the rate-limit error redirect")
	}
}

// Property: POST /auth/login and POST /auth/register refuse undecoded media
// types (415) ahead of the per-IP rate limiters, matching sibling auth routes.
func TestCoreRoutesSpareBudgetOnBadType(t *testing.T) {
	for _, tc := range []struct {
		name, path, legitBody string
		wantCode              int
	}{
		{"POST /auth/login", "/auth/login", `{"email":"alice@example.com","password":"supersecret123"}`, http.StatusOK},
		{"POST /auth/register", "/auth/register", `{"email":"new@example.com","password":"supersecret123"}`, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreBudgetRig(t)
			assertCoreBadTypeSparesBudget(t, r, tc.path, tc.legitBody, tc.wantCode)
		})
	}
}

func newCoreBudgetRig(t *testing.T) *router.Router {
	t.Helper()
	store := newMemoryUserStore()
	mgr := New(AuthConfig{
		JWTSecret:           "limiter-order-core-secret",
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           store,
		AllowInMemoryStores: true,
		LoginRateLimit:      &RateLimiterConfig{MaxAttempts: 5, Window: time.Minute, BlockDuration: time.Minute},
		RegisterRateLimit:   &RateLimiterConfig{MaxAttempts: 5, Window: time.Minute, BlockDuration: time.Minute},
	})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	seedUser(t, store, "alice@example.com", "supersecret123")
	return mountRoutes(mgr)
}

func assertCoreBadTypeSparesBudget(t *testing.T, r *router.Router, path, legitBody string, wantCode int) {
	t.Helper()
	const ip = "203.0.113.50:1234"
	for i := range 5 {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(legitBody))
		req.Header.Set("Content-Type", "text/plain")
		req.RemoteAddr = ip
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("bad media type %d = %d, want 415", i+1, w.Code)
		}
	}
	vals := url.Values{"email": {"alice@example.com"}, "password": {"supersecret123"}}
	xreq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(vals.Encode()))
	xreq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	xreq.Header.Set("Origin", "https://evil.example")
	xreq.Host = "app.example"
	xreq.RemoteAddr = ip
	xw := httptest.NewRecorder()
	r.ServeHTTP(xw, xreq)
	if xw.Code != http.StatusForbidden {
		t.Fatalf("cross-site form = %d, want 403", xw.Code)
	}
	lreq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(legitBody))
	lreq.Header.Set("Content-Type", "application/json")
	lreq.RemoteAddr = ip
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, lreq)
	if lw.Code != wantCode {
		t.Errorf("SECURITY: [limiter-order] 415 text/plain requests consumed %s per-IP budget: legitimate request got %d, want %d", path, lw.Code, wantCode)
	}
}
