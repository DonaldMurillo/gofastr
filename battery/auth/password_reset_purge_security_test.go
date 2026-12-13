package auth

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// A failed passkey purge used to return before the other purges ran, so a
// reset answered 500 with the attacker's session cookie still live. The
// reset carries on with every purge and only then answers 500.
func TestResetPurgeFailStillRevokes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	stolen := f.session(t, "u-alice")
	f.pk.store = failingPurgeStore{f.pk.store}
	if w := f.do(t, "POST", "/forgot-password", "", map[string]string{"email": "alice@example.com"}); w.Code != http.StatusOK {
		t.Fatalf("forgot-password: %d %s", w.Code, w.Body)
	}
	_, mail := f.mail.snapshot()
	w := f.do(t, "POST", "/reset-password", "", map[string]string{"token": extractTokenFromBody(mail), "password": "brandnewpw1"})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("reset with a failed passkey purge: %d %s, want 500", w.Code, w.Body)
	}
	if sess, err := f.mgr.SessionStore().Get(context.Background(), stolen); err == nil && sess != nil {
		t.Fatal("session minted before the reset survived a failed passkey purge")
	}
}

var errProbePurge = probePurgeError{}

type probePurgeError struct{}

func (probePurgeError) Error() string { return "purge down" }

// probePurgeDown is a token store whose table cannot be reached for a purge.
type probePurgeDown struct{ *MemoryMagicLinkTokenStore }

func (probePurgeDown) DeleteTokensForPayload(context.Context, string) (int, error) {
	return 0, errProbePurge
}

// Property: a password reset reports failure when the account's other reset
// links could not be dropped, as it does for a failed magic-link purge.
func TestResetFailsIfSiblingPurgeFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		store  func() MagicLinkTokenStore
		wantOK bool
	}{
		{"store purges", func() MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() }, true},
		{"store cannot purge", func() MagicLinkTokenStore { return probePurgeDown{NewMemoryMagicLinkTokenStore()} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assertSiblingPurgeAnswer(t, tc.store(), tc.wantOK) })
	}
}

// assertSiblingPurgeAnswer resets a password while store holds the account's
// links: 200 with the sibling link spent when it purges, 500 when it cannot.
func assertSiblingPurgeAnswer(t *testing.T, store MagicLinkTokenStore, wantOK bool) {
	t.Helper()
	h := newPurgeHarness(t, "m@example.com", nil)
	h.reset.store = store
	mint := func() string {
		tok, err := createPurposeToken(context.Background(), h.reset.store, purposeReset, h.user.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	stale, used := mint(), mint()
	code := h.post(t, "/auth/reset-password", map[string]string{"token": used, "password": "brandnewpw1"}, "")
	if wantOK {
		if code != http.StatusOK {
			t.Fatalf("reset with a purging store = %d, want 200", code)
		}
		if _, err := h.reset.store.RedeemToken(context.Background(), stale); err == nil {
			t.Fatal("a sibling reset link survived the reset")
		}
		return
	}
	if code != http.StatusInternalServerError {
		t.Fatalf("SECURITY: reset whose sibling-link purge failed answered %d, want 500: the account's other reset links are still live and the caller is told the reset evicted them", code)
	}
}
