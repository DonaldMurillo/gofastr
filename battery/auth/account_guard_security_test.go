package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// noticeSender counts the duplicate-registration notices it is asked to send.
type noticeSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *noticeSender) Send(_ context.Context, to, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, to)
	return nil
}

// One address is mailed at most once per mail cooldown, whatever the number
// of requesting IPs.
func TestRegisterNoticeKeepsMailCooldown(t *testing.T) {
	sender := &noticeSender{}
	store := newMemoryUserStore()
	mgr := New(AuthConfig{
		JWTSecret: "test-secret", SessionTTL: time.Hour, SessionCookie: "session_id",
		UserStore: store, DevMode: true, RegisterEmailSender: sender,
		RegisterRateLimit: &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute, BlockDuration: time.Minute},
	})
	core := NewCorePlugin()
	mgr.Use(core)
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	seedUser(t, store, "holder@example.com", "supersecret1")
	r := mountRoutes(mgr)

	for _, ip := range []string{"203.0.113.1:9", "203.0.113.2:9", "203.0.113.3:9", "203.0.113.4:9", "203.0.113.5:9"} {
		rec := (&cookieJar{}).do(r, http.MethodPost, "/auth/register",
			map[string]string{"email": "holder@example.com", "password": "supersecret1"}, ip)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("duplicate register from %s: %d %s", ip, rec.Code, rec.Body)
		}
	}
	// stop drains the queue, so every notice that will be sent has been.
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mgr.OnStop(stopCtx); err != nil {
		t.Fatal(err)
	}
	sender.mu.Lock()
	n := len(sender.sent)
	sender.mu.Unlock()
	if n != 1 {
		t.Errorf("SECURITY: %d duplicate-registration notices went to one address, want 1", n)
	}
}

// bareSessions is a session store without SessionUserPurger.
type bareSessions struct{ SessionStore }

// A change that could not sign the other sessions out does not answer 200.
// Whether such a store's other sessions can be made to die is an open
// finding: TestRedChangeKillsSessionsWithoutPurger.
func TestChangeFailsIfSessionsStay(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.sessionStore = bareSessions{h.mgr.sessionStore}
	w := h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"})
	if w.Code == http.StatusOK {
		t.Errorf("SECURITY: a change whose store cannot purge sessions answered %d %s, want 500", w.Code, w.Body)
	}
}

// A change that could not drop the mailed sign-ins does not answer 200. A
// store without MagicLinkTokenPurger is warned about and serves on.
func TestChangeFailsIfMailedLinksStay(t *testing.T) {
	h := newPurgeHarness(t, "m@example.com", failingLinkPurge{NewMemoryMagicLinkTokenStore()})
	sess, err := h.mgr.SessionStore().Create(context.Background(), h.user.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	code := h.post(t, "/auth/password", map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}, sess.Token)
	if code == http.StatusOK {
		t.Errorf("SECURITY: a change whose mailed-link purge failed answered %d, want 500", code)
	}
}

// /me does not vouch for a session whose account the store could not confirm.
func TestMeFailsClosedOnLookupError(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.SetUserStore(&flakyUserStore{err: errors.New("connection refused")})
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: h.sess.Token})
	w := httptest.NewRecorder()
	h.r.ServeHTTP(w, req)
	if w.Code == http.StatusOK {
		t.Errorf("SECURITY: /me answered %d for a session whose user lookup failed, want a refusal: %s", w.Code, w.Body)
	}
}
