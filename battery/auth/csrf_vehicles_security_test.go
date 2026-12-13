package auth

// A browser posts from another site with no form and no preflight: an
// <a ping="…"> audit (text/ping) and a CSP or Reporting-API report. From a
// sibling subdomain those carry the SameSite=Strict session cookie, so
// rejectCrossSiteForm must refuse them on every mutating route.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

// browserVehicles are the Content-Types a browser itself puts on a no-preflight
// POST that page script cannot set.
var browserVehicles = []string{"text/ping", "application/csp-report", "application/reports+json"}

func steppedUpSession(t *testing.T, twofa *TwoFAPlugin, r *router.Router) string {
	t.Helper()
	session := loginP17(t, r)
	state, err := twofa.store.GetTwoFA(context.Background(), "u-1")
	if err != nil || state == nil {
		t.Fatalf("setup: GetTwoFA = %v, %v", state, err)
	}
	code := GenerateTOTP(state.Secret, uint64(time.Now().Unix())/30)
	body, _ := json.Marshal(map[string]string{"code": code})
	req := httptest.NewRequest(http.MethodPost, "/auth/2fa/challenge", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "session_id", Value: session})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("setup: challenge = %d (body=%s)", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_id" && c.Value != "" {
			session = c.Value
		}
	}
	return session
}

// siblingPost is what the victim's browser sends for an <a ping> or a CSP
// report aimed at path from https://evil.app.example.com: no preflight, the
// sibling's Origin, same-site Fetch Metadata, and the session cookie.
func siblingPost(path, contentType, session string, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host = "app.example.com"
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", "https://evil.app.example.com")
	req.Header.Set("Sec-Fetch-Site", "same-site")
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: session})
	}
	return req
}

func TestPingPostCannotDisableTwoFA(t *testing.T) {
	_, twofa, r := setupP17(t)
	session := steppedUpSession(t, twofa, r)
	for _, ct := range browserVehicles {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, siblingPost("/auth/2fa/disable", ct, session, "PING"))
		state, err := twofa.store.GetTwoFA(context.Background(), "u-1")
		if err != nil || state == nil || !state.Enabled {
			t.Fatalf("SECURITY: a cross-site POST with Content-Type %s turned the second factor off (status %d)", ct, w.Code)
		}
		if w.Code != http.StatusForbidden {
			t.Errorf("cross-site POST /auth/2fa/disable with Content-Type %s = %d, want 403", ct, w.Code)
		}
	}
}

func TestCSPReportCannotSignOut(t *testing.T) {
	r := setupLoginCSRF(t)
	w := postAuthForm(r, "/auth/login", map[string]string{"Origin": "https://app.example"})
	var session string
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_id" {
			session = c.Value
		}
	}
	if session == "" {
		t.Fatalf("setup: login status %d", w.Code)
	}
	for _, ct := range browserVehicles {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, siblingPost("/auth/logout", ct, session, "{}"))
		me := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		me.AddCookie(&http.Cookie{Name: "session_id", Value: session})
		mw := httptest.NewRecorder()
		r.ServeHTTP(mw, me)
		if mw.Code != http.StatusOK {
			t.Fatalf("SECURITY: a cross-site POST with Content-Type %s signed the session out (logout status %d)", ct, w.Code)
		}
		if w.Code != http.StatusForbidden {
			t.Errorf("cross-site POST /auth/logout with Content-Type %s = %d, want 403", ct, w.Code)
		}
	}
}
