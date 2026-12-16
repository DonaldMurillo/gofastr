package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func durableOAuthStates(t *testing.T, p *OAuth2Plugin) {
	t.Helper()
	store, err := NewSQLOAuthStateStore(sqltest.OpenMemory(t))
	if err != nil {
		t.Fatal(err)
	}
	p.stateStore = store
}

func TestOAuthCallbackReplayRejectedAfterNonceEviction(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "test-access-token"}, // not-a-secret: mock provider response for the replay test
		userResp: &OAuth2UserInfo{
			ID: "eviction-user", Email: "eviction@example.com", EmailVerified: true,
		},
	})
	r := mountOAuth2Routes(mgr)
	p, _ := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	durableOAuthStates(t, p)
	start := httptest.NewRecorder()
	r.ServeHTTP(start, httptest.NewRequest(http.MethodGet, "/auth/oauth/mock", nil))
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatal("redirect did not issue state")
	}
	callback := "/auth/oauth/mock/callback?code=callback-code&state=" + url.QueryEscape(state)
	first := httptest.NewRecorder()
	r.ServeHTTP(first, oauthCallbackReq(callback, state))
	if first.Code != http.StatusFound {
		t.Fatalf("first callback = %d: %s", first.Code, first.Body.String())
	}
	p.noncesMu.Lock()
	for i := 0; len(p.usedNonces) < nonceMaxEntries; i++ {
		p.usedNonces[fmt.Sprintf("later-%d", i)] = time.Now().Add(time.Hour)
	}
	p.lastNonceSweep = time.Now()
	p.noncesMu.Unlock()
	fresh, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(fresh, "mock"); !ok {
		t.Fatal("a fresh flow was locked out by the full replay map")
	}
	replayed := httptest.NewRecorder()
	r.ServeHTTP(replayed, oauthCallbackReq(callback, state))
	if replayed.Code != http.StatusBadRequest {
		t.Fatalf("consumed state accepted after capacity eviction: callback = %d, want 400", replayed.Code)
	}
}

// The map is capped, and at the cap it evicts its earliest-expiring
// entries instead of refusing the callback. This test pinned the old
// fail-closed answer until the 2026-11-01 bug bash: anyone can mint a
// valid bound state, so two requests per entry filled the map and locked
// every user out of OAuth sign-in for the state TTL.
func TestOAuth2NonceMapHasHardCap(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	durableOAuthStates(t, p)
	now := time.Now()
	for i := 0; i < nonceMaxEntries; i++ {
		p.usedNonces[fmt.Sprintf("used-%d", i)] = now.Add(time.Hour)
	}
	p.usedNonces["used-0"] = now.Add(time.Minute) // closest to expiry
	p.lastNonceSweep = now

	state, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("callback refused while the replay-protection map was full")
	}
	if got := len(p.usedNonces); got > nonceMaxEntries {
		t.Fatalf("nonce map grew past its cap: got %d entries", got)
	}
	if _, kept := p.usedNonces["used-0"]; kept {
		t.Error("the earliest-expiring entry survived eviction")
	}
	if got, want := len(p.usedNonces), nonceMaxEntries-nonceEvictBatch+1; got != want {
		t.Errorf("after eviction the map holds %d entries, want %d", got, want)
	}
}

func TestOAuth2NonceSweepIsRateLimitedAndReclaimsExpired(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	now := time.Now()
	p.lastNonceSweep = now
	for i := 0; i < nonceGCThreshold+1; i++ {
		p.usedNonces[fmt.Sprintf("live-%d", i)] = now.Add(time.Hour)
	}
	state, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("fresh valid state was rejected below the nonce cap")
	}
	if !p.lastNonceSweep.Equal(now) {
		t.Fatal("nonce map was rescanned before the sweep interval elapsed")
	}

	p.lastNonceSweep = now.Add(-nonceGCSweepInterval)
	for nonce := range p.usedNonces {
		p.usedNonces[nonce] = now.Add(-time.Second)
	}
	state, err = p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("expired entries were not reclaimed before enforcing the cap")
	}
	if got := len(p.usedNonces); got != 1 {
		t.Fatalf("expired nonce entries survived sweep: got %d, want 1", got)
	}
}
