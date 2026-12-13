package auth

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// raceRacers is how many requests one replay race sends at once.
const raceRacers = 12

// passkeyBackend is where a fixture's passkeys and challenges live: the
// in-memory stores, or SQLite tables with every request on its own
// connection.
type passkeyBackend struct {
	name string
	open func(t *testing.T) (PasskeyStore, MagicLinkTokenStore)
	// ages backdates a's stored passkey by d; expire ends token's life.
	ages   func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration)
	expire func(t *testing.T, f *passkeyFixture, token string)
}

var passkeyBackends = []passkeyBackend{
	{
		name: "memory",
		open: func(*testing.T) (PasskeyStore, MagicLinkTokenStore) {
			return NewMemoryPasskeyStore(), NewMemoryMagicLinkTokenStore()
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) { f.backdate(t, a, d) },
		expire: func(t *testing.T, f *passkeyFixture, token string) {
			ms := f.pk.challenges.(*MemoryMagicLinkTokenStore)
			ms.mu.Lock()
			defer ms.mu.Unlock()
			if e := ms.tokens[token]; e != nil {
				e.expiresAt = time.Now().Add(-time.Second)
			}
		},
	},
	{
		name: "sqlite",
		open: func(t *testing.T) (PasskeyStore, MagicLinkTokenStore) {
			t.Helper()
			db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "passkeys.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			store, err := NewSQLPasskeyStore(db)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			challenges, err := NewSQLMagicLinkTokenStore(db)
			if err != nil {
				t.Fatal(err)
			}
			return store, challenges
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) {
			q := `UPDATE auth_passkeys SET created_at = created_at - $1 WHERE id = $2`
			if _, err := f.pk.store.(*SQLPasskeyStore).db.Exec(q, int64(d/time.Second), b64url.EncodeToString(a.credID)); err != nil {
				t.Fatal(err)
			}
		},
		expire: func(t *testing.T, f *passkeyFixture, token string) {
			q := `UPDATE magic_link_tokens SET expires_at = 1 WHERE token = $1`
			if _, err := f.pk.challenges.(*SQLMagicLinkTokenStore).db.Exec(q, sha256hex(token)); err != nil {
				t.Fatal(err)
			}
		},
	},
}

// fixtureOn builds a fixture whose passkeys and challenges live in b, with
// a ceremony budget no replay race can exhaust.
func (b passkeyBackend) fixtureOn(t *testing.T) *passkeyFixture {
	t.Helper()
	f := newPasskeyFixture(t)
	f.pk.store, f.pk.challenges = b.open(t)
	f.pk.limit = newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}, "passkey")
	return f
}

// racePasskey runs fn from raceRacers goroutines at once and answers how
// many of them returned true.
func racePasskey(fn func() bool) int {
	var mu sync.Mutex
	ok := 0
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range raceRacers {
		wg.Go(func() {
			<-start
			if fn() {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	return ok
}

// enrolDevice registers a device-bound passkey for userID.
func enrolDevice(t *testing.T, f *passkeyFixture, userID string) *fakeAuthenticator {
	t.Helper()
	cookie := f.session(t, userID)
	a := newFakeAuthenticator(t, coseAlgES256)
	a.flags &^= flagBE | flagBS
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", cookie, nil))
	if w := f.do(t, "POST", "/passkey/register", cookie, registerBody(a, ch)); w.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	return a
}

// oldPasskey enrols a passkey for alice and makes it two hours old.
func oldPasskey(t *testing.T, f *passkeyFixture, b passkeyBackend) *fakeAuthenticator {
	t.Helper()
	a := enrolDevice(t, f, "u-alice")
	b.ages(t, f, a, 2*time.Hour)
	return a
}

// held answers how many passkeys userID holds.
func held(t *testing.T, f *passkeyFixture, userID string) int {
	t.Helper()
	creds, err := f.pk.store.ListPasskeys(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return len(creds)
}

// Property: a ceremony challenge is spent once, under a replay race, on
// every store. Of many requests carrying one ceremony, exactly one completes.
func TestPasskeyCeremonyReplayRacesOnce(t *testing.T) {
	ceremonies := []struct {
		name  string
		start func(t *testing.T, f *passkeyFixture, b passkeyBackend) (path, cookie string, body map[string]string, done int)
	}{
		{"registration", func(t *testing.T, f *passkeyFixture, _ passkeyBackend) (string, string, map[string]string, int) {
			alice := f.session(t, "u-alice")
			ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, nil))
			return "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch), http.StatusCreated
		}},
		{"sign-in", func(t *testing.T, f *passkeyFixture, _ passkeyBackend) (string, string, map[string]string, int) {
			a := enrolDevice(t, f, "u-alice")
			ch := challengeOf(t, f.do(t, "POST", "/passkey/login/options", "", nil))
			return "/passkey/login", "", loginBody(a, ch, "u-alice"), http.StatusOK
		}},
		{"step-up", func(t *testing.T, f *passkeyFixture, b passkeyBackend) (string, string, map[string]string, int) {
			a := oldPasskey(t, f, b)
			alice := f.session(t, "u-alice")
			ch := challengeOf(t, f.do(t, "POST", "/passkey/reauth/options", alice, nil))
			return "/passkey/reauth", alice, loginBody(a, ch, "u-alice"), http.StatusOK
		}},
	}
	for _, b := range passkeyBackends {
		for _, c := range ceremonies {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				path, cookie, body, done := c.start(t, f, b)
				if n := racePasskey(func() bool { return f.do(t, "POST", path, cookie, body).Code == done }); n != 1 {
					t.Fatalf("%s: %d requests carrying one ceremony: %d completed, want exactly one", c.name, raceRacers, n)
				}
			})
		}
	}
}

// Property: a step-up proof is spent once, under a replay race, at every
// surface that takes one: the app's handler, register/options and delete.
func TestPasskeyProofSpendsOnce(t *testing.T) {
	surfaces := []struct {
		name  string
		spend func(t *testing.T, f *passkeyFixture, cookie, proof, id string) bool
	}{
		{"RedeemReauthProof", func(_ *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.redeem(cookie, proof) == nil
		}},
		{"register options", func(t *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.do(t, "POST", "/passkey/register/options", cookie, map[string]string{"proof": proof}).Code == http.StatusOK
		}},
		{"delete", func(t *testing.T, f *passkeyFixture, cookie, proof, id string) bool {
			return f.do(t, "POST", "/passkey/delete", cookie, map[string]string{"id": id, "proof": proof}).Code == http.StatusNoContent
		}},
	}
	for _, b := range passkeyBackends {
		for _, s := range surfaces {
			t.Run(b.name+"/"+s.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				a := oldPasskey(t, f, b)
				cookie := f.session(t, "u-alice")
				proof, id := f.proof(t, cookie, a, "u-alice"), b64url.EncodeToString(a.credID)
				if n := racePasskey(func() bool { return s.spend(t, f, cookie, proof, id) }); n != 1 {
					t.Fatalf("%s: %d requests carrying one proof: %d went through, want exactly one", s.name, raceRacers, n)
				}
			})
		}
	}
}

// Property: a credential id is registered once, whoever sends it. Another
// account's registration of a taken id is refused, and two accounts
// registering one id at once store it once.
func TestPasskeyTakenIDRegistersOnce(t *testing.T) {
	for _, b := range passkeyBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a := enrolDevice(t, f, "u-alice")
			alice, bob := f.session(t, "u-alice"), f.session(t, "u-bob")
			same := newFakeAuthenticator(t, coseAlgES256)
			same.credID = a.credID
			ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", bob, nil))
			if w := f.do(t, "POST", "/passkey/register", bob, registerBody(same, ch)); w.Code != http.StatusConflict {
				t.Fatalf("another account registered a taken credential id: %d %s", w.Code, w.Body)
			}
			first, second := newFakeAuthenticator(t, coseAlgES256), newFakeAuthenticator(t, coseAlgES256)
			second.credID = first.credID
			chA := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, nil))
			chB := challengeOf(t, f.do(t, "POST", "/passkey/register/options", bob, nil))
			codes := make([]int, 2)
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() { <-start; codes[0] = f.do(t, "POST", "/passkey/register", alice, registerBody(first, chA)).Code })
			wg.Go(func() { <-start; codes[1] = f.do(t, "POST", "/passkey/register", bob, registerBody(second, chB)).Code })
			close(start)
			wg.Wait()
			created := 0
			for _, c := range codes {
				if c == http.StatusCreated {
					created++
				}
			}
			if created != 1 || held(t, f, "u-alice")+held(t, f, "u-bob") != 2 {
				t.Fatalf("two accounts registered one credential id at once: answers %v, %d passkeys stored beside alice's own, want one 201 and one more",
					codes, held(t, f, "u-alice")+held(t, f, "u-bob")-1)
			}
		})
	}
}

// Property: an expired challenge, binding or proof completes nothing, on
// every store. A ceremony token outlives its TTL for no caller.
func TestPasskeyExpiredTokensAreRefused(t *testing.T) {
	for _, b := range passkeyBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a := oldPasskey(t, f, b)
			alice := f.session(t, "u-alice")
			expiredRegistrationRefused(t, f, b, alice, a)
			expiredChallengeRefused(t, f, b, alice, a)
			expiredProofRefused(t, f, b, alice, a)
		})
	}
}

// expiredRegistrationRefused posts a create ceremony whose challenge, and
// then one whose session binding, is expired. The account's old passkey
// gates registration, so each options request carries a proof it earned.
func expiredRegistrationRefused(t *testing.T, f *passkeyFixture, b passkeyBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range []struct {
		token  func(ch string) string
		refuse string
	}{
		{func(ch string) string { return ch }, "an expired registration challenge registered a passkey"},
		{bindingOf, "an expired session binding registered a passkey"},
	} {
		proof := f.proof(t, alice, a, "u-alice")
		ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, map[string]string{"proof": proof}))
		b.expire(t, f, c.token(ch))
		if w := f.do(t, "POST", "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch)); w.Code == http.StatusCreated {
			t.Fatal(c.refuse)
		}
	}
}

// expiredChallengeRefused posts a sign-in and a step-up whose challenge is
// expired: neither signs in nor earns a proof.
func expiredChallengeRefused(t *testing.T, f *passkeyFixture, b passkeyBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range []struct{ name, options, verify, cookie, refuse string }{
		{"sign-in", "/passkey/login/options", "/passkey/login", "", "an expired sign-in challenge signed in"},
		{"step-up", "/passkey/reauth/options", "/passkey/reauth", alice, "an expired step-up challenge earned a proof"},
	} {
		ch := challengeOf(t, f.do(t, "POST", c.options, c.cookie, nil))
		b.expire(t, f, ch)
		if w := f.do(t, "POST", c.verify, c.cookie, loginBody(a, ch, "u-alice")); w.Code == http.StatusOK || passkeySessionCookie(w) != "" {
			t.Fatalf("%s: %d %s", c.refuse, w.Code, w.Body)
		}
	}
}

// expiredProofRefused spends an expired proof at every surface that takes one.
func expiredProofRefused(t *testing.T, f *passkeyFixture, b passkeyBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	proof := f.proof(t, alice, a, "u-alice")
	b.expire(t, f, proof)
	if err := f.redeem(alice, proof); err == nil {
		t.Fatal("an expired proof confirmed a sensitive action")
	}
	if w := f.do(t, "POST", "/passkey/register/options", alice, map[string]string{"proof": proof}); w.Code == http.StatusOK {
		t.Fatalf("an expired proof opened registration options: %d %s", w.Code, w.Body)
	}
	id := b64url.EncodeToString(a.credID)
	if w := f.do(t, "POST", "/passkey/delete", alice, map[string]string{"id": id, "proof": proof}); w.Code == http.StatusNoContent || held(t, f, "u-alice") != 1 {
		t.Fatalf("an expired proof removed a passkey: %d %s", w.Code, w.Body)
	}
}
