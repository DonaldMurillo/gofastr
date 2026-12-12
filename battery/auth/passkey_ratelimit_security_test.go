package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// forgedPasskeyRequest is a request a page on another origin can send
// without a preflight, or a probe with nothing a passkey route accepts.
type forgedPasskeyRequest struct {
	name        string
	contentType string
	origin      string
	fetchSite   string
	cookie      bool // carries the visitor's own session
}

var forgedPasskeyRequests = []forgedPasskeyRequest{
	{name: "cross-site form", contentType: "application/x-www-form-urlencoded", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "cross-site text", contentType: "text/plain", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "same-site form with the session", contentType: "application/x-www-form-urlencoded", origin: "https://cdn.example.com", fetchSite: "same-site", cookie: true},
	{name: "cookieless JSON probe", contentType: "application/json"},
}

// sendAs posts to a passkey route as one client of the given shape.
func sendAs(t *testing.T, f *passkeyFixture, method, path, cookie string, shape forgedPasskeyRequest) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "https://example.com/auth"+path, strings.NewReader("id=x"))
	if shape.contentType != "" {
		req.Header.Set("Content-Type", shape.contentType)
	}
	if shape.fetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", shape.fetchSite)
	}
	if shape.origin != "" {
		req.Header.Set("Origin", shape.origin)
	}
	if shape.cookie {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
	}
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

// tightenPasskeyLimits gives each passkey limiter a budget of three.
func tightenPasskeyLimits() RateLimiterConfig {
	return RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
}

// A request a passkey POST refuses before its work (a cookieless probe: 401;
// anything but JSON: 415) spends none of the visitor's per-IP budget. The
// limiter ran first, so a page on another origin fired form posts until the
// visitor's IP could no longer sign in with a passkey, step up or manage
// passkeys, from a request that never reached the route's work.
func TestPasskeyRefusedPostsSpendNoBudget(t *testing.T) {
	routes := []struct{ name, path string }{
		{"login options", "/passkey/login/options"}, {"login", "/passkey/login"},
		{"register options", "/passkey/register/options"}, {"register", "/passkey/register"},
		{"rename", "/passkey/rename"}, {"delete", "/passkey/delete"},
		{"reauth options", "/passkey/reauth/options"}, {"reauth", "/passkey/reauth"},
	}
	for _, rt := range routes {
		gated := rt.path != "/passkey/login/options" && rt.path != "/passkey/login"
		for _, shape := range forgedPasskeyRequests {
			if !gated && shape.contentType == "application/json" {
				continue // on an anonymous route that is the request itself
			}
			t.Run(rt.name+"/"+shape.name, func(t *testing.T) {
				assertForgedPostsSpendNothing(t, rt.name, rt.path, gated, shape)
			})
		}
	}
}

// assertForgedPostsSpendNothing sends enough posts of one forged shape to
// spend the route's whole budget, then checks that the visitor's own
// request still gets through.
func assertForgedPostsSpendNothing(t *testing.T, name, path string, gated bool, shape forgedPasskeyRequest) {
	t.Helper()
	f := newPasskeyFixture(t)
	tight := tightenPasskeyLimits()
	f.pk.limit = newScopedRateLimiter(tight, "passkey")
	alice := f.session(t, "u-alice")
	// A route that authenticates names the missing session before it
	// judges the body; an anonymous one names the body.
	want := http.StatusUnsupportedMediaType
	if gated && !shape.cookie {
		want = http.StatusUnauthorized
	}
	refused := true
	for range tight.MaxAttempts {
		refused = refused && sendAs(t, f, "POST", path, alice, shape).Code == want
	}
	cookie := ""
	if gated {
		cookie = alice
	}
	own := f.do(t, "POST", path, cookie, map[string]string{})
	if own.Code == http.StatusTooManyRequests || !refused {
		t.Errorf("%s: the visitor's own request is %d after %d forged posts (each answered %d until the budget ran out: %v)",
			name, own.Code, tight.MaxAttempts, want, refused)
	}
	if w := f.do(t, "POST", "/passkey/login/options", "", map[string]string{}); w.Code != http.StatusOK {
		t.Errorf("%s: forged posts also spent the sign-in options budget: %d %s", name, w.Code, w.Body)
	}
}

// A list read without a session (401) spends none of the list budget: a
// cross-site image or fetch on any page the visitor opens arrives without
// the session cookie, and must not stop the password manager syncing.
func TestPasskeyListRefusalSpendsNoBudget(t *testing.T) {
	f := newPasskeyFixture(t)
	tight := tightenPasskeyLimits()
	f.pk.listLimit = newScopedRateLimiter(tight, "passkey-list")
	for range tight.MaxAttempts {
		req := httptest.NewRequest("GET", "https://example.com/auth/passkey/list", nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Dest", "image")
		w := httptest.NewRecorder()
		f.r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("cookieless list: %d, want 401", w.Code)
		}
	}
	if w := f.do(t, "GET", "/passkey/list", f.session(t, "u-alice"), nil); w.Code != http.StatusOK {
		t.Fatalf("the visitor's own list read after %d cookieless ones: %d %s, want 200", tight.MaxAttempts, w.Code, w.Body)
	}
}

// The autofill options request, which the login page sends on every page
// view, has a budget of its own, and forged posts leave it whole too.
func TestPasskeyAutofillRefusalSpendsNothing(t *testing.T) {
	for _, shape := range forgedPasskeyRequests[:3] {
		t.Run(shape.name, func(t *testing.T) {
			f := newPasskeyFixture(t)
			tight := tightenPasskeyLimits()
			f.pk.autofillLimit = newScopedRateLimiter(tight, "passkey-autofill")
			alice := f.session(t, "u-alice")
			for range tight.MaxAttempts {
				if w := sendAs(t, f, "POST", "/passkey/login/options?autofill=1", alice, shape); w.Code != http.StatusUnsupportedMediaType {
					t.Fatalf("forged autofill options: %d, want 415", w.Code)
				}
			}
			if w := f.do(t, "POST", "/passkey/login/options?autofill=1", "", nil); w.Code != http.StatusOK {
				t.Fatalf("autofill options after %d forged posts: %d %s, want 200", tight.MaxAttempts, w.Code, w.Body)
			}
		})
	}
}
