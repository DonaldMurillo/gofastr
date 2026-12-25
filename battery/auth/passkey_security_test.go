package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── rate-limit bypass & forgery resistance ─────────────────────────────────

type pkForgedReq struct {
	name, contentType, origin, fetchSite string
	cookie                               bool
}

var pkForgedReqs = []pkForgedReq{
	{name: "cross-site form", contentType: "application/x-www-form-urlencoded", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "cross-site text", contentType: "text/plain", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "same-site form with the session", contentType: "application/x-www-form-urlencoded", origin: "https://cdn.example.com", fetchSite: "same-site", cookie: true},
	{name: "cookieless JSON probe", contentType: "application/json"},
}

func pkSendForged(f *passkeyFixture, method, path, cookie string, s pkForgedReq) *httptest.ResponseRecorder {
	var opts []reqOption
	for k, v := range map[string]string{"Content-Type": s.contentType, "Sec-Fetch-Site": s.fetchSite, "Origin": s.origin} {
		if v != "" {
			opts = append(opts, withReqHeader(k, v))
		}
	}
	if s.cookie {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return f.doRaw(method, path, strings.NewReader("id=x"), opts...)
}

func TestPasskeyRefusedPostsSpendNoBudget(t *testing.T) {
	for _, rt := range []struct {
		name, path string
		anon       bool
	}{
		{"login options", "/passkey/login/options", true}, {"login", "/passkey/login", true},
		{"register options", "/passkey/register/options", false}, {"register", "/passkey/register", false},
		{"rename", "/passkey/rename", false}, {"delete", "/passkey/delete", false},
		{"reauth options", "/passkey/reauth/options", false}, {"reauth", "/passkey/reauth", false},
	} {
		for _, shape := range pkForgedReqs {
			if rt.anon && shape.contentType == "application/json" {
				continue
			}
			t.Run(rt.name+"/"+shape.name, func(t *testing.T) {
				f := newPasskeyFixture(t)
				f.pk.limit = newScopedRateLimiter(pkTightLimit(3), "passkey")
				alice := f.session(t, "u-alice")
				ownCookie, want := alice, http.StatusUnsupportedMediaType
				if rt.anon {
					ownCookie = ""
				} else if !shape.cookie {
					want = http.StatusUnauthorized
				}
				pkAssertForgedSpendsNothing(t, f, rt.name, rt.path, alice, ownCookie, want, shape)
			})
		}
	}
}

func pkAssertForgedSpendsNothing(t *testing.T, f *passkeyFixture, name, path, alice, ownCookie string, want int, shape pkForgedReq) {
	t.Helper()
	for range 3 {
		wantCode(t, pkSendForged(f, "POST", path, alice, shape), want)
	}
	if f.post(t, path, ownCookie, map[string]string{}).Code == http.StatusTooManyRequests {
		t.Errorf("%s: visitor's own request got 429 after forged posts", name)
	}
	wantCode(t, f.post(t, "/passkey/login/options", "", map[string]string{}), http.StatusOK)
}

func TestPasskeyListRefusalSpendsNoBudget(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.listLimit = newScopedRateLimiter(pkTightLimit(3), "passkey-list")
	for range 3 {
		wantCode(t, f.doRaw("GET", "/passkey/list", nil, withReqHeader("Sec-Fetch-Site", "cross-site"), withReqHeader("Sec-Fetch-Dest", "image")), http.StatusUnauthorized)
	}
	wantCode(t, f.do(t, "GET", "/passkey/list", f.session(t, "u-alice"), nil), http.StatusOK)
}

func TestPasskeyAutofillRefusalSpendsNothing(t *testing.T) {
	for _, shape := range pkForgedReqs[:3] {
		t.Run(shape.name, func(t *testing.T) {
			f := newPasskeyFixture(t)
			f.pk.autofillLimit = newScopedRateLimiter(pkTightLimit(3), "passkey-autofill")
			alice := f.session(t, "u-alice")
			for range 3 {
				wantCode(t, pkSendForged(f, "POST", "/passkey/login/options?autofill=1", alice, shape), http.StatusUnsupportedMediaType)
			}
			wantCode(t, f.post(t, "/passkey/login/options?autofill=1", "", nil), http.StatusOK)
		})
	}
}

// ─── step-up & reauth security ──────────────────────────────────────────────

func TestReauthLookupErrorFailsClosed(t *testing.T) {
	f := newPasskeyFixture(t)
	old := f.enrol(t, "u-alice")
	f.age(t, old)
	alice := f.session(t, "u-alice")
	fresh := f.enrolIn(t, alice, map[string]string{"proof": f.proof(t, alice, old, "u-alice")})
	var armed atomic.Bool
	var reads atomic.Int32
	base := f.pk.store.(*MemoryPasskeyStore)
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onGet: func(ctx context.Context, id []byte) (PasskeyCredential, error) {
			reads.Add(1)
			if armed.CompareAndSwap(true, false) {
				return PasskeyCredential{}, errors.New("transient: connection reset")
			}
			return base.GetPasskey(ctx, id)
		},
	}
	rch := f.optCh(t, "/passkey/reauth/options", alice, nil)
	armed.Store(true)
	if w := f.post(t, "/passkey/reauth", alice, loginBody(fresh, rch, "u-alice")); armed.Load() || w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), `"proof"`) {
		t.Fatalf("after lookup error: armed=%v code=%d body=%s", armed.Load(), w.Code, w.Body)
	}
	rch = f.optCh(t, "/passkey/reauth/options", alice, nil)
	reads.Store(0)
	if w := f.post(t, "/passkey/reauth", alice, loginBody(fresh, rch, "u-alice")); w.Code != http.StatusForbidden || reads.Load() != 1 {
		t.Fatalf("too-new passkey: %d after %d reads, want 403 after 1", w.Code, reads.Load())
	}
}

func TestSQLPasskeyKeepsPredateOrder(t *testing.T) {
	store := sqlPasskeyStore(t, sqltest.OpenMemory(t))
	second := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	sess, a := &Session{UserID: "u-alice", CreatedAt: second.Add(400 * time.Millisecond)}, newFakeAuthenticator(t, coseAlgES256)
	c := PasskeyCredential{ID: a.credID, UserID: "u-alice", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: second.Add(900 * time.Millisecond)}
	pkMust(t, store.AddPasskey(context.Background(), c, 20))
	got, err := store.GetPasskey(context.Background(), a.credID)
	pkMust(t, err)
	if (&PasskeyPlugin{config: PasskeyConfig{ReauthMinAge: time.Hour}}).reauthEligible(got, sess, time.Now()) {
		t.Fatalf("passkey made at %v after session %v read back as %v and predated it", c.CreatedAt, sess.CreatedAt, got.CreatedAt)
	}
}

func TestPasskeyBaseStaysSameOrigin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	m := regexp.MustCompile(`const BASE = (/.*/);`).FindStringSubmatch(passkeyJS)
	if m == nil {
		t.Fatal("BASE regex not found in passkey.js")
	}
	script := `const BASE = ` + m[1] + `; for (const b of ["/", "/auth/", "/a//b"]) { if (BASE.test(b) && new URL(b + "/passkey/login", "https://app.example/").host !== "app.example") console.log("CROSS " + JSON.stringify(b)); }`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	pkMust(t, err)
	if s := strings.TrimSpace(string(out)); s != "" {
		t.Fatalf("accepted base aims ceremony at another origin: %s", s)
	}
}

func TestAnonymousRefusalNamesNoAccount(t *testing.T) {
	f := newPasskeyFixture(t)
	a, forger := f.enrol(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	forger.credID, forger.flags = a.credID, a.flags
	wantCode(t, f.login(t, forger, "u-alice"), http.StatusUnauthorized)
	wantCode(t, f.login(t, a, "u-bob"), http.StatusUnauthorized)
	reasons := map[string]bool{}
	for _, ev := range f.sink.findByKindAll("passkey.refused") {
		if ev.UserID != "" {
			t.Fatalf("unverified sign-in wrote refused event for %q (reason %s)", ev.UserID, ev.Meta["reason"])
		}
		reasons[ev.Meta["reason"]] = true
	}
	if !reasons["signature"] || !reasons["user_handle"] {
		t.Fatalf("refused events %v, want signature and user_handle", reasons)
	}
}

func TestOptionsFlagDecodeIsStrict(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := &http.Cookie{Name: "session_id", Value: f.session(t, "u-alice")}
	for _, raw := range []string{`{"conditional":false,"conditional":true}`, `{"Conditional":true}`} {
		if w := f.doRaw("POST", "/passkey/register/options", strings.NewReader(raw), withContentType("application/json"), withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(cookie)); !strings.Contains(w.Body.String(), `"userVerification":"required"`) {
			t.Errorf("%s asked for conditional create: %s", raw, w.Body)
		}
	}
}

func TestReauthProofIsTheSessions(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	first, second := f.session(t, "u-alice"), f.session(t, "u-alice")
	pkWantErrIs(t, f.redeem(second, f.proof(t, first, a, "u-alice")), ErrReauthRequired)
	pkMust(t, f.redeem(first, f.proof(t, first, a, "u-alice")))
}

func TestPasskeyChangesNeedStepUp(t *testing.T) {
	f := newPasskeyFixture(t)
	old := f.enrol(t, "u-alice")
	f.age(t, old)
	alice, other := f.session(t, "u-alice"), f.session(t, "u-alice")
	wantStepUp := func(w *httptest.ResponseRecorder) {
		t.Helper()
		wantErrReason(t, w, http.StatusForbidden, "passkey_reauth_required")
	}
	wantStepUp(f.post(t, "/passkey/register/options", alice, nil))
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]bool{"conditional": true}))
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]string{"proof": f.proof(t, other, old, "u-alice")}))
	p := f.proof(t, alice, old, "u-alice")
	wantCode(t, f.post(t, "/passkey/register/options", alice, map[string]string{"proof": p}), http.StatusOK)
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]string{"proof": p}))
	id := b64url.EncodeToString(old.credID)
	wantStepUp(f.post(t, "/passkey/delete", alice, map[string]string{"id": id}))
	wantCode(t, f.post(t, "/passkey/delete", alice, map[string]string{"id": id, "proof": f.proof(t, alice, old, "u-alice")}), http.StatusNoContent)
	wantCode(t, f.post(t, "/passkey/register/options", alice, nil), http.StatusOK)
}

func TestPasskeyAddedNotifiesTheOwner(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	if to, body := f.notices.snapshot(); to != "alice@example.com" || !strings.Contains(body, "A new passkey") || !strings.Contains(body, "remove it") {
		t.Fatalf("added-passkey notice to %q: %q", to, body)
	}
	base := AuthConfig{AllowInMemoryStores: true}
	pkWantErrSub(t, pkBootPlugin(base, PasskeyConfig{}), "NoticeSender")
	pkWantErr(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true, RegisterEmailSender: &stubEmailSender{}}, PasskeyConfig{}), "RegisterEmailSender stood in for NoticeSender")
	pkMust(t, pkBootPlugin(base, PasskeyConfig{NoticeSender: &stubEmailSender{}}))
	pkMust(t, pkBootPlugin(base, PasskeyConfig{NoAddedNotice: true}))
	pkMust(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true, DevMode: true}, PasskeyConfig{}))
}

// ─── replay, race, & expiry across memory + SQLite ──────────────────────────

const pkRaceRacers = 12

type pkBackend struct {
	name   string
	open   func(t *testing.T) (PasskeyStore, MagicLinkTokenStore)
	ages   func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration)
	expire func(t *testing.T, f *passkeyFixture, token string)
}

var pkBackends = []pkBackend{
	{
		name: "memory",
		open: func(*testing.T) (PasskeyStore, MagicLinkTokenStore) {
			return NewMemoryPasskeyStore(), NewMemoryMagicLinkTokenStore()
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) { f.backdate(t, a, d) },
		expire: func(_ *testing.T, f *passkeyFixture, token string) {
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
			pkMust(t, err)
			t.Cleanup(func() { _ = db.Close() })
			challenges, err := NewSQLMagicLinkTokenStore(db)
			pkMust(t, err)
			return sqlPasskeyStore(t, db), challenges
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) {
			tokMustExecSQL(t, f.pk.store.(*SQLPasskeyStore).db, `UPDATE auth_passkeys SET created_at = created_at - $1 WHERE id = $2`, int64(d/time.Second), b64url.EncodeToString(a.credID))
		},
		expire: func(t *testing.T, f *passkeyFixture, token string) {
			tokMustExecSQL(t, f.pk.challenges.(*SQLMagicLinkTokenStore).db, `UPDATE magic_link_tokens SET expires_at = 1 WHERE token = $1`, sha256hex(token))
		},
	},
}

func (b pkBackend) fixtureOn(t *testing.T) *passkeyFixture {
	t.Helper()
	f := newPasskeyFixture(t)
	f.pk.store, f.pk.challenges = b.open(t)
	f.pk.limit = newScopedRateLimiter(pkTightLimit(1000), "passkey")
	return f
}

func pkRace(fn func() bool) int {
	var ok atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range pkRaceRacers {
		wg.Go(func() {
			<-start
			if fn() {
				ok.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	return int(ok.Load())
}

func pkOldOn(t *testing.T, f *passkeyFixture, b pkBackend) *fakeAuthenticator {
	t.Helper()
	a := f.enrol(t, "u-alice")
	b.ages(t, f, a, 2*time.Hour)
	return a
}

func pkCountOf(t *testing.T, f *passkeyFixture, userID string) int {
	t.Helper()
	creds, err := f.pk.store.ListPasskeys(context.Background(), userID)
	pkMust(t, err)
	return len(creds)
}

func TestPasskeyCeremonyReplayRacesOnce(t *testing.T) {
	ceremonies := []struct {
		name  string
		start func(*testing.T, *passkeyFixture, pkBackend) (string, string, map[string]string, int)
	}{
		{"registration", func(t *testing.T, f *passkeyFixture, _ pkBackend) (string, string, map[string]string, int) {
			alice := f.session(t, "u-alice")
			return "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), f.optCh(t, "/passkey/register/options", alice, nil)), http.StatusCreated
		}},
		{"sign-in", func(t *testing.T, f *passkeyFixture, _ pkBackend) (string, string, map[string]string, int) {
			return "/passkey/login", "", loginBody(f.enrol(t, "u-alice"), f.optCh(t, "/passkey/login/options", "", nil), "u-alice"), http.StatusOK
		}},
		{"step-up", func(t *testing.T, f *passkeyFixture, b pkBackend) (string, string, map[string]string, int) {
			a, alice := pkOldOn(t, f, b), f.session(t, "u-alice")
			return "/passkey/reauth", alice, loginBody(a, f.optCh(t, "/passkey/reauth/options", alice, nil), "u-alice"), http.StatusOK
		}},
	}
	for _, b := range pkBackends {
		for _, c := range ceremonies {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				path, cookie, body, done := c.start(t, f, b)
				if n := pkRace(func() bool { return f.post(t, path, cookie, body).Code == done }); n != 1 {
					t.Fatalf("%s: %d racers: %d completed, want 1", c.name, pkRaceRacers, n)
				}
			})
		}
	}
}

func TestPasskeyProofSpendsOnce(t *testing.T) {
	surfaces := []struct {
		name  string
		spend func(*testing.T, *passkeyFixture, string, string, string) bool
	}{
		{"RedeemReauthProof", func(_ *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.redeem(cookie, proof) == nil
		}},
		{"register options", func(t *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.post(t, "/passkey/register/options", cookie, map[string]string{"proof": proof}).Code == http.StatusOK
		}},
		{"delete", func(t *testing.T, f *passkeyFixture, cookie, proof, id string) bool {
			return f.post(t, "/passkey/delete", cookie, map[string]string{"id": id, "proof": proof}).Code == http.StatusNoContent
		}},
	}
	for _, b := range pkBackends {
		for _, s := range surfaces {
			t.Run(b.name+"/"+s.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				a, cookie := pkOldOn(t, f, b), f.session(t, "u-alice")
				proof, id := f.proof(t, cookie, a, "u-alice"), b64url.EncodeToString(a.credID)
				if n := pkRace(func() bool { return s.spend(t, f, cookie, proof, id) }); n != 1 {
					t.Fatalf("%s: %d racers: %d went through, want 1", s.name, pkRaceRacers, n)
				}
			})
		}
	}
}

func TestPasskeyTakenIDRegistersOnce(t *testing.T) {
	for _, b := range pkBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a, alice, bob := f.enrol(t, "u-alice"), f.session(t, "u-alice"), f.session(t, "u-bob")
			same := newFakeAuthenticator(t, coseAlgES256)
			same.credID = a.credID
			wantCode(t, f.post(t, "/passkey/register", bob, registerBody(same, f.optCh(t, "/passkey/register/options", bob, nil))), http.StatusConflict)

			first, second := newFakeAuthenticator(t, coseAlgES256), newFakeAuthenticator(t, coseAlgES256)
			second.credID = first.credID
			chA, chB := f.optCh(t, "/passkey/register/options", alice, nil), f.optCh(t, "/passkey/register/options", bob, nil)
			codes := pkRaceTwo(
				func() int { return f.post(t, "/passkey/register", alice, registerBody(first, chA)).Code },
				func() int { return f.post(t, "/passkey/register", bob, registerBody(second, chB)).Code },
			)
			created := 0
			for _, c := range codes {
				if c == http.StatusCreated {
					created++
				}
			}
			if created != 1 || pkCountOf(t, f, "u-alice")+pkCountOf(t, f, "u-bob") != 2 {
				t.Fatalf("concurrent duplicate credID: answers %v, total held %d", codes, pkCountOf(t, f, "u-alice")+pkCountOf(t, f, "u-bob"))
			}
		})
	}
}

func pkRaceTwo(fnA, fnB func() int) [2]int {
	var out [2]int
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { <-start; out[0] = fnA() })
	wg.Go(func() { <-start; out[1] = fnB() })
	close(start)
	wg.Wait()
	return out
}

func TestPasskeyExpiredTokensAreRefused(t *testing.T) {
	for _, b := range pkBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a, alice := pkOldOn(t, f, b), f.session(t, "u-alice")
			pkExpiredRegRefused(t, f, b, alice, a)
			pkExpiredChalRefused(t, f, b, alice, a)
			pkExpiredProofRefused(t, f, b, alice, a)
		})
	}
}

func pkExpiredRegRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range []struct {
		token  func(string) string
		refuse string
	}{
		{func(ch string) string { return ch }, "expired registration challenge registered a passkey"},
		{bindingOf, "expired session binding registered a passkey"},
	} {
		ch := f.optCh(t, "/passkey/register/options", alice, map[string]string{"proof": f.proof(t, alice, a, "u-alice")})
		b.expire(t, f, c.token(ch))
		if f.post(t, "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch)).Code == http.StatusCreated {
			t.Fatal(c.refuse)
		}
	}
}

func pkExpiredChalRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range [][4]string{
		{"/passkey/login/options", "/passkey/login", "", "expired sign-in challenge signed in"},
		{"/passkey/reauth/options", "/passkey/reauth", alice, "expired step-up challenge earned a proof"},
	} {
		ch := f.optCh(t, c[0], c[2], nil)
		b.expire(t, f, ch)
		if w := f.post(t, c[1], c[2], loginBody(a, ch, "u-alice")); w.Code == http.StatusOK || passkeySessionCookie(w) != "" {
			t.Fatalf("%s: %d %s", c[3], w.Code, w.Body)
		}
	}
}

func pkExpiredProofRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	proof := f.proof(t, alice, a, "u-alice")
	b.expire(t, f, proof)
	pkWantErr(t, f.redeem(alice, proof), "expired proof confirmed sensitive action")
	if w := f.post(t, "/passkey/register/options", alice, map[string]string{"proof": proof}); w.Code == http.StatusOK {
		t.Fatalf("expired proof opened registration options: %d %s", w.Code, w.Body)
	}
	if w := f.post(t, "/passkey/delete", alice, map[string]string{"id": b64url.EncodeToString(a.credID), "proof": proof}); w.Code == http.StatusNoContent || pkCountOf(t, f, "u-alice") != 1 {
		t.Fatalf("expired proof removed a passkey: %d %s", w.Code, w.Body)
	}
}

// ─── reset races & session purge failures ───────────────────────────────────

func (f *passkeyFixture) pkSessionsOf(userID string) int {
	mem := f.mgr.SessionStore().(*MemorySessionStore)
	mem.mu.RLock()
	defer mem.mu.RUnlock()
	n := 0
	for _, s := range mem.sessions {
		if s.UserID == userID {
			n++
		}
	}
	return n
}

func TestPasskeyLoginOvertakenByReset(t *testing.T) {
	f := newPasskeyFixture(t)
	a, base := f.enrol(t, "u-alice"), f.pk.store.(*MemoryPasskeyStore)
	var once sync.Once
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onRecordUse: func(ctx context.Context, id []byte, old, next uint32, backedUp bool, at time.Time) (bool, error) {
			wrote, err := base.RecordPasskeyUse(ctx, id, old, next, backedUp, at)
			once.Do(func() { f.resetAlice(t) })
			return wrote, err
		},
	}
	if f.login(t, a, "u-alice").Code == http.StatusOK || f.pkSessionsOf("u-alice") != 0 {
		t.Error("SECURITY: passkey sign-in overtaken by reset succeeded or left live session")
	}
}

func TestPasskeyResetPurgesBeforeRevoke(t *testing.T) {
	f := newPasskeyFixture(t)
	a, base := f.enrol(t, "u-alice"), f.pk.store.(*MemoryPasskeyStore)
	var tok string
	var once sync.Once
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onDeleteAll: func(ctx context.Context, userID string) (int, error) {
			once.Do(func() {
				w := f.login(t, a, "u-alice")
				wantCode(t, w, http.StatusOK)
				tok = passkeySessionCookie(w)
			})
			return base.DeletePasskeysForUser(ctx, userID)
		},
	}
	f.resetAlice(t)
	if tok == "" {
		t.Fatal("setup: reset never purged passkeys")
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), tok); err == nil {
		t.Error("SECURITY: passkey session minted during reset survived it")
	}
}

type failingPurgeSessions struct{ SessionStore }

func (failingPurgeSessions) DeleteByUser(context.Context, string) (int, error) {
	return 0, errors.New("connection reset")
}

func TestResetFailsWhenRevokeFails(t *testing.T) {
	f := newPasskeyFixture(t)
	f.mgr.sessionStore = failingPurgeSessions{f.mgr.sessionStore}
	wantCode(t, f.post(t, "/reset-password", "", map[string]string{"token": f.requestResetToken(t, "alice@example.com"), "password": "brandnewpw1"}), http.StatusInternalServerError)
}

func TestPasswordChangeFailsWhenRevokeFails(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.sessionStore = failingPurgeSessions{h.mgr.sessionStore}
	wantCode(t, h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}), http.StatusInternalServerError)
}

// ─── review & enrolling-session hardening ───────────────────────────────────

func TestPasskeyRegistrationIsBoundToItsSession(t *testing.T) {
	f := newPasskeyFixture(t)
	asker, other, a := f.session(t, "u-alice"), f.session(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	if f.post(t, "/passkey/register", other, registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))).Code == http.StatusCreated {
		t.Fatal("another session completed asking session's registration")
	}
	body := registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))
	delete(body, "binding")
	if f.post(t, "/passkey/register", asker, body).Code == http.StatusCreated {
		t.Fatal("registration without session binding accepted")
	}
	wantCode(t, f.post(t, "/passkey/register", asker, registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))), http.StatusCreated)
}

func TestStepUpAcceptsAMissingUserHandle(t *testing.T) {
	f := newPasskeyFixture(t)
	a, s := f.enrol(t, "u-alice"), f.session(t, "u-alice")
	f.age(t, a)
	step := func(handle string) *httptest.ResponseRecorder {
		body := loginBody(a, f.optCh(t, "/passkey/reauth/options", s, nil), "u-alice")
		body["userHandle"] = handle
		return f.post(t, "/passkey/reauth", s, body)
	}
	if w := step(""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "proof") {
		t.Fatalf("step-up without user handle: %d %s", w.Code, w.Body)
	}
	if step(b64url.EncodeToString([]byte("u-bob"))).Code == http.StatusOK {
		t.Fatal("step-up with another account's handle accepted")
	}
	body := loginBody(a, f.optCh(t, "/passkey/login/options", "", nil), "u-alice")
	body["userHandle"] = ""
	wantCode(t, f.post(t, "/passkey/login", "", body), http.StatusBadRequest)
}

type pkNoVerifiedStore struct{ UserStore }

func TestNoticeNeedsAVerifiedChecker(t *testing.T) {
	cfg := AuthConfig{AllowInMemoryStores: true, UserStore: pkNoVerifiedStore{newMemoryUserStore()}}
	pkWantErrSub(t, pkBootPlugin(cfg, PasskeyConfig{NoticeSender: &stubEmailSender{}}), "EmailVerifiedChecker")
	pkMust(t, pkBootPlugin(cfg, PasskeyConfig{NoAddedNotice: true}))
}

type pkScopeStore struct {
	mu     sync.Mutex
	scopes []string
	n      map[string]int
}

func (s *pkScopeStore) Allow(_ context.Context, key string, cfg RateLimiterConfig) (bool, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil {
		s.n = map[string]int{}
	}
	s.scopes = append(s.scopes, cfg.Scope)
	s.n[cfg.Scope+"|"+key]++
	return s.n[cfg.Scope+"|"+key] <= cfg.MaxAttempts, time.Minute, nil
}

func TestPasskeyBackgroundLimitsKeepTheirOwnScope(t *testing.T) {
	store, cfg := &pkScopeStore{}, pkTightLimit(2)
	cfg.Scope, cfg.Store = "pk", store
	p := NewPasskeyPlugin(PasskeyConfig{RateLimit: &cfg})
	req := func() *http.Request { return httptest.NewRequest("GET", "https://example.com/auth/passkey/list", nil) }
	for range 3 {
		p.listLimit.guard(httptest.NewRecorder(), req())
		p.autofillLimit.guard(httptest.NewRecorder(), req())
	}
	if !p.limit.guard(httptest.NewRecorder(), req()) {
		t.Fatal("background requests spent ceremonies' budget under shared scope")
	}
	if got := slices.Compact(slices.Sorted(slices.Values(store.scopes))); !slices.Equal(got, []string{"pk", "pk-autofill", "pk-list"}) {
		t.Fatalf("scopes %v", got)
	}
}

func TestReauthOptionsLeaveTheStoresSliceAlone(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice")
	young, old := creds[0], creds[0]
	young.ID, young.CreatedAt, old.CreatedAt = []byte("young-passkey-id"), time.Now().Add(time.Hour), time.Now().Add(-48*time.Hour)
	shared := []PasskeyCredential{young, old}
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: f.pk.store.(*MemoryPasskeyStore),
		onList:             func(context.Context, string) ([]PasskeyCredential, error) { return shared, nil },
	}
	w := f.post(t, "/passkey/reauth/options", f.session(t, "u-alice"), nil)
	wantCode(t, w, http.StatusOK)
	if ac := decodeJSON[pkOptionsResp](t, w).PublicKey.Allow; len(ac) != 1 || ac[0].ID != b64url.EncodeToString(old.ID) {
		t.Fatalf("allowCredentials %+v, want only old passkey", ac)
	}
	if string(shared[0].ID) != "young-passkey-id" || len(shared[1].ID) == 0 {
		t.Fatalf("store's slice was rewritten: %+v", shared)
	}
}

func TestStaleDeleteKeepsTheProof(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	s := f.session(t, "u-alice")
	proof := f.proof(t, s, a, "u-alice")
	wantCode(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString([]byte("no-such-passkey")), "proof": proof}), http.StatusNotFound)
	wantCode(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID), "proof": proof}), http.StatusNoContent)
}

func (f *passkeyFixture) pkSetSessionCreatedAt(t *testing.T, token string, fn func(time.Time) time.Time) {
	t.Helper()
	ms := f.mgr.SessionStore().(*MemorySessionStore)
	ms.mu.Lock()
	defer ms.mu.Unlock()
	s := ms.sessions[token]
	if s == nil {
		t.Fatal("no such session")
	}
	s.CreatedAt = fn(s.CreatedAt)
}

func TestEnrollingSessionIsGated(t *testing.T) {
	f := newPasskeyFixture(t)
	s := f.session(t, "u-alice")
	a := f.enrolIn(t, s, nil)
	f.backdate(t, a, 4*time.Hour)
	f.pkSetSessionCreatedAt(t, s, func(c time.Time) time.Time { return c.Add(-5 * time.Hour) })
	wantErrReason(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID)}), http.StatusForbidden, "passkey_signin_required")
}

func TestZeroSessionTimeIsGated(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	s := f.session(t, "u-alice")
	f.pkSetSessionCreatedAt(t, s, func(time.Time) time.Time { return time.Time{} })
	if f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID)}).Code == http.StatusNoContent {
		t.Fatal("session with no sign-in time removed passkey without proof")
	}
}

func TestAddedNoticeCarriesNoCallerText(t *testing.T) {
	f := newPasskeyFixture(t)
	s := f.session(t, "u-alice")
	body := registerBody(newFakeAuthenticator(t, coseAlgES256), f.optCh(t, "/passkey/register/options", s, nil))
	body["name"] = `<a href="https://evil.example/r">Restore access</a>`
	wantCode(t, f.post(t, "/passkey/register", s, body), http.StatusCreated)
	if to, got := f.notices.delivered(t, 10*time.Second); to != "alice@example.com" || strings.Contains(got, "evil.example") || strings.Contains(got, "<a") {
		t.Fatalf("notice to %q carried caller text: %q", to, got)
	}
}

func TestAddedNoticeSkipsUnverifiedAddress(t *testing.T) {
	f := newPasskeyFixture(t)
	f.users.byID["u-alice"].emailVerified = false
	f.enrol(t, "u-alice")
	if to, _ := f.notices.snapshot(); to != "" {
		t.Fatalf("notice mailed to unverified %q", to)
	}
}
