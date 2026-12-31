package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/noderender"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── compact test assertions ────────────────────────────────────────────────

func pkMust(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func pkWantErr(t testing.TB, err error, msg string) {
	t.Helper()
	if err == nil {
		t.Error(msg)
	}
}

func pkWantErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func pkWantErrSub(t testing.TB, err error, sub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("err = %v, want substring %q", err, sub)
	}
}

// ─── passkey fixture & helpers ──────────────────────────────────────────────

type passkeyFixture struct {
	mgr     *AuthManager
	users   *memoryUserStore
	pk      *PasskeyPlugin
	twofa   *TwoFAPlugin
	sink    *recordingSink
	mail    *stubEmailSender
	notices *stubEmailSender
	r       *router.Router
}

func newPasskeyFixture(t *testing.T) *passkeyFixture {
	t.Helper()
	return newPasskeyFixtureFor(t, "example.com", "https://example.com")
}

func newPasskeyFixtureFor(t *testing.T, rpID, origin string) *passkeyFixture {
	t.Helper()
	store := newUserStoreWithPassword()
	sink, mail, notices := &recordingSink{}, &stubEmailSender{}, &stubEmailSender{}
	mgr := New(AuthConfig{
		JWTSecret: "test-secret", AllowInMemoryStores: true,
		SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: store, AuditSink: sink,
	})
	pk := NewPasskeyPlugin(PasskeyConfig{NoticeSender: notices, RPID: rpID, Origins: []string{origin}, OnSuccessURL: "/app", TwoFactorURL: "/2fa"})
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(twofa)
	mgr.Use(pk)
	mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://example.com", EmailSender: mail}))
	pkMust(t, mgr.Init(nil))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pk.OnStop(ctx)
	})
	f := &passkeyFixture{mgr: mgr, users: store.memoryUserStore, pk: pk, twofa: twofa, sink: sink, mail: mail, notices: notices, r: mountRoutes(mgr)}
	f.addUser("u-alice", "alice@example.com")
	f.addUser("u-bob", "bob@example.com")
	return f
}

func (f *passkeyFixture) addUser(id, email string) {
	e := &storeEntry{user: &BasicUser{ID: id, Email: email}, hash: passwordPlaceholderHash, emailVerified: true}
	f.users.users[email], f.users.byID[id] = e, e
}

func (f *passkeyFixture) session(t *testing.T, userID string) string {
	t.Helper()
	sess, _, err := f.mgr.MintSession(context.Background(), userID, time.Hour)
	pkMust(t, err)
	return sess.Token
}

func (f *passkeyFixture) do(t *testing.T, method, path, cookie string, body any) *httptest.ResponseRecorder {
	t.Helper()
	opts := []reqOption{withReqHeader("Sec-Fetch-Site", "same-origin")}
	if cookie != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return serveJSON(f.r, method, "https://example.com/auth"+path, body, opts...)
}

func (f *passkeyFixture) post(t *testing.T, path, cookie string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, "POST", path, cookie, body)
}

func (f *passkeyFixture) doRaw(method, path string, body io.Reader, opts ...reqOption) *httptest.ResponseRecorder {
	return serveReq(f.r, method, "https://example.com/auth"+path, body, opts...)
}

type pkCredDesc struct {
	ID         string   `json:"id"`
	Transports []string `json:"transports"`
}

type pkOptionsResp struct {
	Binding   string `json:"binding"`
	PublicKey struct {
		Challenge string         `json:"challenge"`
		Exclude   []pkCredDesc   `json:"excludeCredentials"`
		Allow     []pkCredDesc   `json:"allowCredentials"`
		Sel       map[string]any `json:"authenticatorSelection"`
	} `json:"publicKey"`
}

var bindings sync.Map

func bindingOf(challenge string) string {
	b, _ := bindings.Load(challenge)
	s, _ := b.(string)
	return s
}

func challengeOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	wantCode(t, w, http.StatusOK)
	out := decodeJSON[pkOptionsResp](t, w)
	ch, err := b64url.DecodeString(out.PublicKey.Challenge)
	pkMust(t, err)
	if out.Binding != "" {
		bindings.Store(string(ch), out.Binding)
	}
	return string(ch)
}

func (f *passkeyFixture) optCh(t *testing.T, path, cookie string, body any) string {
	t.Helper()
	return challengeOf(t, f.post(t, path, cookie, body))
}

func registerBody(a *fakeAuthenticator, challenge string) map[string]string {
	cdj, att := a.register(challenge)
	return map[string]string{
		"name": "Laptop", "id": b64url.EncodeToString(a.credID),
		"clientDataJSON": b64url.EncodeToString(cdj), "attestationObject": b64url.EncodeToString(att), "binding": bindingOf(challenge),
	}
}

func pkLoginPayload(a *fakeAuthenticator, cdj, ad, sig []byte, userID string) map[string]string {
	return map[string]string{
		"id": b64url.EncodeToString(a.credID), "clientDataJSON": b64url.EncodeToString(cdj),
		"authenticatorData": b64url.EncodeToString(ad), "signature": b64url.EncodeToString(sig), "userHandle": b64url.EncodeToString([]byte(userID)),
	}
}

func loginBody(a *fakeAuthenticator, challenge, userID string) map[string]string {
	cdj, ad, sig := a.assert(challenge)
	return pkLoginPayload(a, cdj, ad, sig, userID)
}

func (f *passkeyFixture) enrolIn(t *testing.T, cookie string, optsBody any) *fakeAuthenticator {
	t.Helper()
	a := newFakeAuthenticator(t, coseAlgES256)
	a.flags &^= flagBE | flagBS
	wantCode(t, f.post(t, "/passkey/register", cookie, registerBody(a, f.optCh(t, "/passkey/register/options", cookie, optsBody))), http.StatusCreated)
	return a
}

func (f *passkeyFixture) enrol(t *testing.T, userID string) *fakeAuthenticator {
	t.Helper()
	return f.enrolIn(t, f.session(t, userID), nil)
}

func (f *passkeyFixture) login(t *testing.T, a *fakeAuthenticator, userID string) *httptest.ResponseRecorder {
	t.Helper()
	return f.post(t, "/passkey/login", "", loginBody(a, f.optCh(t, "/passkey/login/options", "", nil), userID))
}

func passkeySessionCookie(w *httptest.ResponseRecorder) string {
	if c := findCookie(w, "session_id"); c != nil {
		return c.Value
	}
	return ""
}

type passkeyList struct {
	RPID, UserID, UserName string
	Passkeys               []struct {
		ID, Name, AAGUID, DeviceType string
		Transports                   []string
	}
}

func (f *passkeyFixture) listOf(t *testing.T, cookie string) passkeyList {
	t.Helper()
	w := f.do(t, "GET", "/passkey/list", cookie, nil)
	wantCode(t, w, http.StatusOK)
	return decodeJSON[passkeyList](t, w)
}

func (f *passkeyFixture) reauth(t *testing.T, cookie string, a *fakeAuthenticator, userID string) *httptest.ResponseRecorder {
	t.Helper()
	return f.post(t, "/passkey/reauth", cookie, loginBody(a, f.optCh(t, "/passkey/reauth/options", cookie, nil), userID))
}

func (f *passkeyFixture) proof(t *testing.T, cookie string, a *fakeAuthenticator, userID string) string {
	t.Helper()
	w := f.reauth(t, cookie, a, userID)
	out := decodeJSON[struct{ Proof string }](t, w)
	if out.Proof == "" {
		t.Fatalf("step-up: %d %s", w.Code, w.Body)
	}
	return out.Proof
}

func (f *passkeyFixture) redeem(cookie, proof string) error {
	req := httptest.NewRequest("POST", "https://example.com/account/delete", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
	}
	return f.pk.RedeemReauthProof(req, proof)
}

func (f *passkeyFixture) age(t *testing.T, a *fakeAuthenticator) {
	t.Helper()
	f.backdate(t, a, 2*time.Hour)
}

func (f *passkeyFixture) backdate(t *testing.T, a *fakeAuthenticator, d time.Duration) {
	t.Helper()
	ms := f.pk.store.(*MemoryPasskeyStore)
	ms.mu.Lock()
	defer ms.mu.Unlock()
	c, ok := ms.creds[string(a.credID)]
	if !ok {
		t.Fatal("backdate: no such passkey")
	}
	c.CreatedAt = c.CreatedAt.Add(-d)
	ms.creds[string(a.credID)] = c
}

func (f *passkeyFixture) requestResetToken(t *testing.T, email string) string {
	t.Helper()
	wantCode(t, f.post(t, "/forgot-password", "", map[string]string{"email": email}), http.StatusOK)
	_, mail := f.mail.snapshot()
	return extractTokenFromBody(mail)
}

func (f *passkeyFixture) resetAlice(t *testing.T) *passkeyFixture {
	t.Helper()
	wantCode(t, f.post(t, "/reset-password", "", map[string]string{"token": f.requestResetToken(t, "alice@example.com"), "password": "brandnewpw1"}), http.StatusOK)
	return f
}

func enableTwoFA(t *testing.T, f *passkeyFixture, userID string) {
	t.Helper()
	pkMust(t, f.twofa.store.SetTwoFA(context.Background(), userID, &TwoFAState{Enabled: true, Verified: true, Secret: GenerateSecret()}))
}

func offersOnly(t *testing.T, w *httptest.ResponseRecorder, want *fakeAuthenticator, what string) {
	t.Helper()
	if allow := decodeJSON[pkOptionsResp](t, w).PublicKey.Allow; len(allow) != 1 || allow[0].ID != b64url.EncodeToString(want.credID) {
		t.Fatalf("allowCredentials offered %s: %s", what, w.Body)
	}
}

func refusedTooNew(t *testing.T, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reason":"passkey_too_new"`) {
		t.Fatalf("%s: %d %s", what, w.Code, w.Body)
	}
}

func pkBootPlugin(cfg AuthConfig, pk PasskeyConfig, extra ...AuthPlugin) error {
	cfg.JWTSecret, cfg.SessionTTL, cfg.SessionCookie = "s", time.Hour, "sid"
	if cfg.UserStore == nil {
		cfg.UserStore = newMemoryUserStore()
	}
	if pk.RPID == "" {
		pk.RPID = "example.com"
	}
	if len(pk.Origins) == 0 {
		pk.Origins = []string{"https://example.com"}
	}
	mgr := New(cfg)
	for _, p := range extra {
		mgr.Use(p)
	}
	mgr.Use(NewPasskeyPlugin(pk))
	return mgr.Init(nil)
}

func pkTightLimit(n int) RateLimiterConfig {
	return RateLimiterConfig{MaxAttempts: n, Window: time.Minute, BlockDuration: time.Minute}
}

type (
	pkDurableSessions struct{ *MemorySessionStore }
	brokenTwoFAStore  struct{ TwoFAStore }
	failingPurgeStore struct{ PasskeyStore }
	pkReadSpy         struct{ read bool }
)

func (brokenTwoFAStore) GetTwoFA(context.Context, string) (*TwoFAState, error) {
	return nil, errors.New("2fa store down")
}
func (failingPurgeStore) DeletePasskeysForUser(context.Context, string) (int, error) {
	return 0, errors.New("db down")
}
func (r *pkReadSpy) Read([]byte) (int, error) { r.read = true; return 0, io.EOF }

// ─── passkey endpoints ──────────────────────────────────────────────────────

func TestPasskeyRegisterThenSignIn(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	w := f.login(t, a, "u-alice")
	wantCode(t, w, http.StatusOK)
	if !strings.Contains(w.Body.String(), `"redirect":"/app"`) || w.Header().Get("Cache-Control") == "" {
		t.Fatalf("login response: %s %v", w.Body, w.Header())
	}
	if sess, err := f.mgr.SessionStore().Get(context.Background(), passkeySessionCookie(w)); err != nil || sess.UserID != "u-alice" || sess.PendingTwoFactor {
		t.Fatalf("session: %+v %v", sess, err)
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 || creds[0].SignCount != a.count || creds[0].LastUsedAt.IsZero() || creds[0].Name != "Laptop" {
		t.Fatalf("stored: %+v", creds)
	}
}

func TestPasskeyChallengeIsSingleUse(t *testing.T) {
	f := newPasskeyFixture(t)
	a, ch := f.enrol(t, "u-alice"), f.optCh(t, "/passkey/login/options", "", nil)
	wantCode(t, f.post(t, "/passkey/login", "", loginBody(a, ch, "u-alice")), http.StatusOK)
	a.count++
	wantCode(t, f.post(t, "/passkey/login", "", loginBody(a, ch, "u-alice")), http.StatusUnauthorized)
}

func TestPasskeyRegisterNeedsSession(t *testing.T) {
	f := newPasskeyFixture(t)
	for _, path := range []string{"/passkey/register/options", "/passkey/register", "/passkey/delete"} {
		wantCode(t, f.post(t, path, "", map[string]string{}), http.StatusUnauthorized)
	}
	wantCode(t, f.do(t, "GET", "/passkey/list", "", nil), http.StatusUnauthorized)
}

func TestPasskeyRegisterOthersChallenge(t *testing.T) {
	f := newPasskeyFixture(t)
	ch := f.optCh(t, "/passkey/register/options", f.session(t, "u-bob"), nil)
	wantCode(t, f.post(t, "/passkey/register", f.session(t, "u-alice"), registerBody(newFakeAuthenticator(t, coseAlgES256), ch)), http.StatusBadRequest)
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 0 {
		t.Fatalf("stored %+v", creds)
	}
}

func TestPasskeyChallengePurposes(t *testing.T) {
	f := newPasskeyFixture(t)
	alice, a := f.session(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	wantCode(t, f.post(t, "/passkey/register", alice, registerBody(a, f.optCh(t, "/passkey/login/options", "", nil))), http.StatusBadRequest)
	ownCh, err := createPurposeToken(context.Background(), f.pk.challenges, purposePasskeyLogin, "u-alice", time.Minute)
	pkMust(t, err)
	before := len(f.sink.findByKindAll("passkey.refused"))
	wantCode(t, f.post(t, "/passkey/register", alice, registerBody(a, ownCh)), http.StatusBadRequest)
	if evs := f.sink.findByKindAll("passkey.refused"); len(evs) != before+1 || evs[len(evs)-1].Meta["reason"] != "challenge" {
		t.Fatalf("refusal events %+v, want one more with reason challenge", evs)
	}
	wantCode(t, f.post(t, "/passkey/login", "", loginBody(f.enrol(t, "u-alice"), f.optCh(t, "/passkey/register/options", alice, nil), "u-alice")), http.StatusUnauthorized)
}

func TestPasskeyUserHandleMustMatch(t *testing.T) {
	f := newPasskeyFixture(t)
	if w := f.login(t, f.enrol(t, "u-alice"), "u-bob"); w.Code != http.StatusUnauthorized || passkeySessionCookie(w) != "" {
		t.Fatalf("alice's passkey claimed bob: %d", w.Code)
	}
}

func TestPasskeySignCountMustAdvance(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	wantCode(t, f.login(t, a, "u-alice"), http.StatusOK)
	a.count--
	wantCode(t, f.login(t, a, "u-alice"), http.StatusUnauthorized)
	if f.sink.findByKind("passkey.clone_suspected") == nil {
		t.Fatal("no passkey.clone_suspected event")
	}
}

func TestPasskeyZeroCounterSignsIn(t *testing.T) {
	f := newPasskeyFixture(t)
	alice, a := f.session(t, "u-alice"), newFakeAuthenticator(t, coseAlgEdDSA)
	wantCode(t, f.post(t, "/passkey/register", alice, registerBody(a, f.optCh(t, "/passkey/register/options", alice, nil))), http.StatusCreated)
	for range 2 {
		a.count = 0
		cdj, ad := a.clientData("webauthn.get", f.optCh(t, "/passkey/login/options", "", nil)), a.authData(a.flags, nil)
		wantCode(t, f.post(t, "/passkey/login", "", pkLoginPayload(a, cdj, ad, a.sign(ad, cdj), "u-alice")), http.StatusOK)
	}
}

func TestPasskeyRegisterNeedsSecondFactor(t *testing.T) {
	f := newPasskeyFixture(t)
	early := f.session(t, "u-alice")
	enableTwoFA(t, f, "u-alice")
	for _, cookie := range []string{f.session(t, "u-alice"), early} {
		wantCode(t, f.post(t, "/passkey/register/options", cookie, nil), http.StatusForbidden)
	}
}

func TestPasskeyLoginKeepsSecondFactor(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	enableTwoFA(t, f, "u-alice")
	w := f.login(t, a, "u-alice")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"two_factor_required":true`) || !strings.Contains(w.Body.String(), `"redirect":"/2fa"`) {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	if sess, err := f.mgr.SessionStore().Get(context.Background(), passkeySessionCookie(w)); err != nil || !sess.PendingTwoFactor {
		t.Fatalf("session not pending: %+v %v", sess, err)
	}
}

func TestPasskeyDeleteOnlyOwn(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	id, alice := map[string]string{"id": b64url.EncodeToString(a.credID)}, f.session(t, "u-alice")
	wantCode(t, f.post(t, "/passkey/delete", f.session(t, "u-bob"), id), http.StatusNotFound)
	if w := f.do(t, "GET", "/passkey/list", alice, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id["id"]) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	wantCode(t, f.post(t, "/passkey/delete", alice, id), http.StatusNoContent)
	wantCode(t, f.login(t, a, "u-alice"), http.StatusNotFound)
}

func TestPasskeyClaimRemovesPasskeys(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	pkMust(t, f.mgr.claimAccount(context.Background(), "u-alice", "magic_link", "", true))
	wantCode(t, f.login(t, a, "u-alice"), http.StatusNotFound)
}

func TestPasskeyBodyIsStrict(t *testing.T) {
	f := newPasskeyFixture(t)
	a, ch := f.enrol(t, "u-alice"), f.optCh(t, "/passkey/login/options", "", nil)
	body := loginBody(a, ch, "u-alice")
	body["extra"] = "x"
	wantCode(t, f.post(t, "/passkey/login", "", body), http.StatusBadRequest)
	body = loginBody(a, ch, "u-alice")
	body["signature"] += "=="
	wantCode(t, f.post(t, "/passkey/login", "", body), http.StatusBadRequest)
}

func TestPasskeyProdRefusesMemoryStores(t *testing.T) {
	pkWantErrSub(t, pkBootPlugin(AuthConfig{SessionStore: pkDurableSessions{NewMemorySessionStore()}}, PasskeyConfig{NoAddedNotice: true}), "in-memory stores")
}
func TestPasskeyBadOriginFailsInit(t *testing.T) {
	pkWantErr(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true}, PasskeyConfig{NoAddedNotice: true, Origins: []string{"https://evil.example"}}), "Init accepted origin outside RP ID")
}
func TestPasskeyTwoFactorNeedsURL(t *testing.T) {
	pkWantErrSub(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true}, PasskeyConfig{NoAddedNotice: true}, NewTwoFAPlugin(TwoFAConfig{})), "TwoFactorURL")
}

func TestPasskeyRegisterIDMustMatch(t *testing.T) {
	f := newPasskeyFixture(t)
	alice := f.session(t, "u-alice")
	body := registerBody(newFakeAuthenticator(t, coseAlgES256), f.optCh(t, "/passkey/register/options", alice, nil))
	body["id"] = b64url.EncodeToString([]byte("some-other-credential"))
	wantCode(t, f.post(t, "/passkey/register", alice, body), http.StatusBadRequest)
}

func TestPasskeyPerUserCap(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.config.MaxPerUser = 2
	f.enrol(t, "u-alice")
	f.enrol(t, "u-alice")
	wantCode(t, f.post(t, "/passkey/register/options", f.session(t, "u-alice"), nil), http.StatusConflict)
}

func TestPasskeyResetRemovesPasskeys(t *testing.T) {
	f := newPasskeyFixture(t)
	a, b := f.enrol(t, "u-alice"), f.enrol(t, "u-bob")
	f.resetAlice(t)
	wantCode(t, f.login(t, a, "u-alice"), http.StatusNotFound)
	wantCode(t, f.login(t, b, "u-bob"), http.StatusOK)
}

func TestPasskeyCapHoldsAtRegister(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.config.MaxPerUser = 2
	f.enrol(t, "u-alice")
	alice := f.session(t, "u-alice")
	ch1, ch2 := f.optCh(t, "/passkey/register/options", alice, nil), f.optCh(t, "/passkey/register/options", alice, nil)
	wantCode(t, f.post(t, "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch1)), http.StatusCreated)
	wantCode(t, f.post(t, "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch2)), http.StatusConflict)
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 2 {
		t.Fatalf("stored %d passkeys, want 2", len(creds))
	}
}

func TestPasskeyBackupEligibleIsFixed(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	a.flags |= flagBE
	wantCode(t, f.login(t, a, "u-alice"), http.StatusUnauthorized)
}

func TestPasskeyRoutesAreRateLimited(t *testing.T) {
	for _, rt := range [][2]string{
		{"POST", "/passkey/login/options"}, {"POST", "/passkey/login"},
		{"POST", "/passkey/register/options"}, {"POST", "/passkey/register"},
		{"GET", "/passkey/list"}, {"POST", "/passkey/rename"}, {"POST", "/passkey/delete"},
		{"POST", "/passkey/reauth/options"}, {"POST", "/passkey/reauth"},
	} {
		f := newPasskeyFixture(t)
		f.pk.limit, f.pk.listLimit = newScopedRateLimiter(pkTightLimit(2), "passkey"), newScopedRateLimiter(pkTightLimit(2), "passkey-list")
		alice := f.session(t, "u-alice")
		f.do(t, rt[0], rt[1], alice, nil)
		f.do(t, rt[0], rt[1], alice, nil)
		wantCode(t, f.do(t, rt[0], rt[1], alice, nil), http.StatusTooManyRequests)
	}
}

func TestPasskeyOptionsNeedJSON(t *testing.T) {
	f := newPasskeyFixture(t)
	alice := &http.Cookie{Name: "session_id", Value: f.session(t, "u-alice")}
	for _, path := range []string{"/passkey/login/options", "/passkey/register/options"} {
		wantCode(t, f.doRaw("POST", path, strings.NewReader("{}"), withContentType("text/plain"), withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(alice)), http.StatusUnsupportedMediaType)
	}
}

func TestPasskeyDefaultPortFailsInit(t *testing.T) {
	for id, o := range map[string]string{"example.com": "https://example.com:443", "localhost": "http://localhost:80"} {
		pkWantErr(t, (webauthnRP{ID: id, Origins: []string{o}}).validate(), "validate accepted "+o)
	}
}

func TestPasskeyTwoFADownFailsClosed(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.twofa.store = brokenTwoFAStore{f.twofa.store}
	if w := f.login(t, a, "u-alice"); w.Code != http.StatusInternalServerError || passkeySessionCookie(w) != "" {
		t.Fatalf("login with 2FA down: %d %s", w.Code, w.Body)
	}
	if !slices.ContainsFunc(f.sink.snapshot(), func(ev SecurityEvent) bool {
		return ev.Kind == "login.failed" && ev.Meta["reason"] == "twofa_failclosed" && ev.Meta["via"] == "passkey"
	}) {
		t.Fatalf("no login.failed twofa_failclosed event: %+v", f.sink.snapshot())
	}
}

func TestPasskeyMarkersLeaveUntrustedIR(t *testing.T) {
	got := string(noderender.RenderKind("button", map[string]any{
		"data-passkey-delete": "/auth", "data-passkey-login": "/auth", "data-passkey-register": "/auth",
		"data-passkey-rename": "/auth", "data-passkey-reauth": "/auth", "data-passkey-upgrade": "/auth",
		"data-passkey-autofill": "/auth", "data-passkey-list": "/auth", "text": "View invoice",
	}, nil))
	if strings.Contains(got, "data-passkey-") {
		t.Fatalf("untrusted IR kept passkey marker: %s", got)
	}
}

func TestPasskeyNameRefusesBadInput(t *testing.T) {
	for in, want := range map[string]bool{
		"Laptop": true, "  ": true, strings.Repeat("é", 64): true,
		strings.Repeat("a", 65): false, "bad\xff": false, "bell\a": false, "rtl\u202eexe": false,
	} {
		if _, ok := passkeyName(in); ok != want {
			t.Errorf("passkeyName(%q) ok = %v, want %v", in, ok, want)
		}
	}
	if got, _ := passkeyName("  "); got != "Passkey" {
		t.Errorf("blank name = %q, want Passkey", got)
	}
}

func TestPasskeyLongUserIDRefused(t *testing.T) {
	f := newPasskeyFixture(t)
	long := strings.Repeat("u", maxUserHandleLen+1)
	f.addUser(long, "long@example.com")
	wantCode(t, f.post(t, "/passkey/register/options", f.session(t, long), nil), http.StatusInternalServerError)
}

func TestPasskeyUserLookupFailIs500(t *testing.T) {
	f := newPasskeyFixture(t)
	alice := f.session(t, "u-alice")
	f.mgr.userStore = &hookUserStore{memoryUserStore: f.users, onFindByID: func(context.Context, string) (User, error) { return nil, errors.New("db down") }}
	wantCode(t, f.post(t, "/passkey/register/options", alice, nil), http.StatusInternalServerError)
}

func TestPasskeyLostRaceIs409(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: f.pk.store.(*MemoryPasskeyStore),
		onRecordUse:        func(context.Context, []byte, uint32, uint32, bool, time.Time) (bool, error) { return false, nil },
	}
	if w := f.login(t, a, "u-alice"); w.Code != http.StatusConflict || passkeySessionCookie(w) != "" {
		t.Fatalf("lost race: %d %s, want 409 and no session", w.Code, w.Body)
	}
}

func TestPasskeyRefusalReasonIsACode(t *testing.T) {
	f := newPasskeyFixture(t)
	body := loginBody(f.enrol(t, "u-alice"), f.optCh(t, "/passkey/login/options", "", nil), "u-alice")
	body["clientDataJSON"] = b64url.EncodeToString([]byte(`{"type":"INJECTED reason","challenge":"eA","origin":"https://example.com"}`))
	wantCode(t, f.post(t, "/passkey/login", "", body), http.StatusUnauthorized)
	codes := map[string]bool{
		"client_data": true, "challenge": true, "attestation": true, "credential_mismatch": true,
		"unknown_credential": true, "user_handle": true, "signature": true, "backup_eligibility": true, "account_gone": true,
	}
	evs := f.sink.findByKindAll("passkey.refused")
	if len(evs) == 0 {
		t.Fatal("no passkey.refused event")
	}
	for _, ev := range evs {
		if !codes[ev.Meta["reason"]] {
			t.Errorf("reason %q is not a fixed code", ev.Meta["reason"])
		}
	}
}

func TestPasskeyResetFailsIfPurgeFails(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	f.pk.store = failingPurgeStore{f.pk.store}
	wantCode(t, f.post(t, "/reset-password", "", map[string]string{"token": f.requestResetToken(t, "alice@example.com"), "password": "brandnewpw1"}), http.StatusInternalServerError)
}

func TestPasskeyListDoesNotSpendCeremonyLimit(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.limit, f.pk.listLimit = newScopedRateLimiter(pkTightLimit(2), "passkey"), newScopedRateLimiter(pkTightLimit(50), "passkey-list")
	alice := f.session(t, "u-alice")
	for range 5 {
		wantCode(t, f.do(t, "GET", "/passkey/list", alice, nil), http.StatusOK)
	}
	wantCode(t, f.post(t, "/passkey/login/options", "", nil), http.StatusOK)
}

func TestPasskeyAutofillOptionsHaveTheirOwnLimit(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.limit, f.pk.autofillLimit = newScopedRateLimiter(pkTightLimit(2), "passkey"), newScopedRateLimiter(pkTightLimit(4), "passkey-autofill")
	const autofill = "/passkey/login/options?autofill=1"
	for range 4 {
		wantCode(t, f.post(t, autofill, "", nil), http.StatusOK)
	}
	body := &pkReadSpy{}
	if w := f.doRaw("POST", autofill, body, withContentType("application/json"), withReqHeader("Sec-Fetch-Site", "same-origin")); w.Code != http.StatusTooManyRequests || body.read {
		t.Fatalf("fifth autofill options: %d (body read %v), want 429 before body", w.Code, body.read)
	}
	wantCode(t, f.post(t, "/passkey/login/options", "", nil), http.StatusOK)
}

// ─── passkey management & step-up ───────────────────────────────────────────

func TestPasskeyUnknownCredentialIs404(t *testing.T) {
	f := newPasskeyFixture(t)
	stranger := newFakeAuthenticator(t, coseAlgES256)
	w := f.login(t, stranger, "u-alice")
	wantErrReason(t, w, http.StatusNotFound, "passkey_unknown_credential")
	a := f.enrol(t, "u-alice")
	a.credID, a.signer = slices.Clone(a.credID), stranger.signer
	w2 := f.login(t, a, "u-alice")
	wantCode(t, w2, http.StatusUnauthorized)
	if e404, e401 := decodeJSONMap(t, w), decodeJSONMap(t, w2); e404["error"] == nil || e404["error"] != e401["error"] {
		t.Fatalf("404 message %v differs from 401's %v", e404["error"], e401["error"])
	}
}

func TestPasskeyKeepsTransportsAndAAGUID(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie, a := f.session(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	a.aaguid = []byte{0xea, 0x9b, 0x8d, 0x66, 0x4d, 0x01, 0x1d, 0x21, 0x3c, 0xe4, 0xb6, 0xb4, 0x8c, 0xb5, 0x75, 0xd4}
	body := map[string]any{"transports": []string{"internal", "carrier-pigeon", "hybrid", "internal"}}
	for k, v := range registerBody(a, f.optCh(t, "/passkey/register/options", cookie, nil)) {
		body[k] = v
	}
	wantCode(t, f.post(t, "/passkey/register", cookie, body), http.StatusCreated)
	list := f.listOf(t, cookie)
	if len(list.Passkeys) != 1 || !slices.Equal(list.Passkeys[0].Transports, []string{"hybrid", "internal"}) ||
		list.Passkeys[0].AAGUID != "ea9b8d66-4d01-1d21-3ce4-b6b48cb575d4" || list.Passkeys[0].DeviceType != "multiDevice" {
		t.Fatalf("stored passkey: %+v", list)
	}
	if ex := decodeJSON[pkOptionsResp](t, f.post(t, "/passkey/register/options", cookie, nil)).PublicKey.Exclude; len(ex) != 1 || !slices.Equal(ex[0].Transports, []string{"hybrid", "internal"}) {
		t.Fatalf("excludeCredentials: %+v", ex)
	}
}

func TestPasskeyListNamesTheAccount(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	if list := f.listOf(t, f.session(t, "u-alice")); list.RPID != "example.com" || list.UserID != b64url.EncodeToString([]byte("u-alice")) || list.UserName != "alice@example.com" ||
		list.Passkeys[0].DeviceType != "singleDevice" || list.Passkeys[0].AAGUID != "" {
		t.Fatalf("list: %+v", list)
	}
}

func TestPasskeyRenameOnlyOwn(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	alice, bob, id := f.session(t, "u-alice"), f.session(t, "u-bob"), b64url.EncodeToString(a.credID)
	wantCode(t, f.post(t, "/passkey/rename", bob, map[string]string{"id": id, "name": "Mine now"}), http.StatusNotFound)
	wantCode(t, f.post(t, "/passkey/rename", alice, map[string]string{"id": id, "name": "bad\u0007name"}), http.StatusBadRequest)
	wantCode(t, f.post(t, "/passkey/rename", alice, map[string]string{"id": id, "name": "  Phone  "}), http.StatusNoContent)
	if got := f.listOf(t, alice).Passkeys[0].Name; got != "Phone" {
		t.Fatalf("name after rename: %q", got)
	}
	if f.sink.findByKind("passkey.renamed") == nil {
		t.Fatal("no passkey.renamed event")
	}
	wantCode(t, f.post(t, "/passkey/rename", "", map[string]string{"id": id, "name": "x"}), http.StatusUnauthorized)
}

func TestPasskeyConditionalCreate(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := f.session(t, "u-alice")
	w := f.post(t, "/passkey/register/options", cookie, map[string]bool{"conditional": true})
	if decodeJSON[pkOptionsResp](t, w).PublicKey.Sel["userVerification"] != "preferred" {
		t.Fatalf("conditional options: %s", w.Body)
	}
	quiet := newFakeAuthenticator(t, coseAlgES256)
	quiet.flags &^= flagUP | flagUV
	wantCode(t, f.post(t, "/passkey/register", cookie, registerBody(quiet, challengeOf(t, w))), http.StatusCreated)
	for _, flag := range []byte{flagUP, flagUV} {
		loud := newFakeAuthenticator(t, coseAlgES256)
		loud.flags &^= flag
		wantCode(t, f.post(t, "/passkey/register", cookie, registerBody(loud, f.optCh(t, "/passkey/register/options", cookie, nil))), http.StatusBadRequest)
	}
	quiet.flags |= flagUP
	wantCode(t, f.login(t, quiet, "u-alice"), http.StatusUnauthorized)
}

func TestPasskeyReauthProof(t *testing.T) {
	f := newPasskeyFixture(t)
	a, b := f.enrol(t, "u-alice"), f.enrol(t, "u-bob")
	f.age(t, a)
	f.age(t, b)
	alice, bob := f.session(t, "u-alice"), f.session(t, "u-bob")
	offersOnly(t, f.post(t, "/passkey/reauth/options", alice, nil), a, "another account's passkey")
	pkWantErrIs(t, f.redeem(bob, f.proof(t, alice, a, "u-alice")), ErrReauthRequired)
	proof := f.proof(t, alice, a, "u-alice")
	pkMust(t, f.redeem(alice, proof))
	pkWantErrIs(t, f.redeem(alice, proof), ErrReauthRequired)
	pkWantErrIs(t, f.redeem(alice, ""), ErrReauthRequired)
	if f.sink.findByKind("passkey.reauthenticated") == nil {
		t.Fatal("no passkey.reauthenticated event")
	}
	wantCode(t, f.reauth(t, alice, b, "u-bob"), http.StatusNotFound)
	wantCode(t, f.post(t, "/passkey/reauth", alice, loginBody(a, f.optCh(t, "/passkey/login/options", "", nil), "u-alice")), http.StatusUnauthorized)
	wantCode(t, f.post(t, "/passkey/reauth/options", "", nil), http.StatusUnauthorized)
}

func TestPasskeyReauthProofNeedsFullSession(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	alice := f.session(t, "u-alice")
	proof := f.proof(t, alice, a, "u-alice")
	pkMust(t, f.mgr.SessionStore().(*MemorySessionStore).MarkPendingTwoFactor(context.Background(), alice))
	pkWantErrIs(t, f.redeem(alice, proof), ErrReauthRequired)
}

func TestPasskeyReauthProofRefusesPreTwoFactorSession(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	old := f.session(t, "u-alice")
	proof := f.proof(t, old, a, "u-alice")
	enableTwoFA(t, f, "u-alice")
	wantCode(t, f.post(t, "/passkey/reauth/options", old, nil), http.StatusForbidden)
	pkWantErrIs(t, f.redeem(old, proof), ErrReauthRequired)
}

func TestPasskeyRegisterOptionsToleratesOtherBodies(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := f.session(t, "u-alice")
	for _, body := range []any{nil, map[string]any{}, map[string]any{"name": "Laptop"}, map[string]any{"conditional": "yes"}} {
		w := f.post(t, "/passkey/register/options", cookie, body)
		if w.Code != http.StatusOK || decodeJSON[pkOptionsResp](t, w).PublicKey.Sel["userVerification"] != "required" {
			t.Errorf("body %v: %d %s", body, w.Code, w.Body)
		}
	}
}

func TestPasskeyReauthRefusesNewPasskeys(t *testing.T) {
	f := newPasskeyFixture(t)
	old := f.enrol(t, "u-alice")
	f.age(t, old)
	alice := f.session(t, "u-alice")
	fresh := f.enrolIn(t, alice, map[string]string{"proof": f.proof(t, alice, old, "u-alice")})
	offersOnly(t, f.post(t, "/passkey/reauth/options", alice, nil), old, "passkey registered in this session")
	refusedTooNew(t, f.reauth(t, alice, fresh, "u-alice"), "passkey registered in this session")
	f.backdate(t, fresh, 5*time.Second)
	later := f.session(t, "u-alice")
	offersOnly(t, f.post(t, "/passkey/reauth/options", later, nil), old, "passkey younger than ReauthMinAge")
	refusedTooNew(t, f.reauth(t, later, fresh, "u-alice"), "passkey younger than ReauthMinAge")
	body := loginBody(fresh, f.optCh(t, "/passkey/reauth/options", later, nil), "u-alice")
	body["signature"] = b64url.EncodeToString([]byte("not a signature"))
	refusedTooNew(t, f.post(t, "/passkey/reauth", later, body), "too-new passkey with bad signature")
	wantCode(t, f.reauth(t, later, old, "u-alice"), http.StatusOK)
}

func TestPasskeyReauthOptionsTellTooNewFromNone(t *testing.T) {
	f := newPasskeyFixture(t)
	f.addUser("u-carol", "carol@example.com")
	f.backdate(t, f.enrol(t, "u-bob"), 5*time.Second)
	refusedTooNew(t, f.post(t, "/passkey/reauth/options", f.session(t, "u-bob"), nil), "only a new passkey")
	wantErrReason(t, f.post(t, "/passkey/reauth/options", f.session(t, "u-carol"), nil), http.StatusNotFound, "passkey_not_found")
}

func TestPasskeyReauthChallengeIsTheSessionsAccount(t *testing.T) {
	f := newPasskeyFixture(t)
	a, b := f.enrol(t, "u-alice"), f.enrol(t, "u-bob")
	f.age(t, a)
	f.age(t, b)
	wantCode(t, f.post(t, "/passkey/reauth", f.session(t, "u-alice"), loginBody(a, f.optCh(t, "/passkey/reauth/options", f.session(t, "u-bob"), nil), "u-alice")), http.StatusUnauthorized)
}

func TestPasskeyReauthNeedsAPasskeyOlderThanTheSession(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.config.ReauthMinAge = 0
	alice := f.session(t, "u-alice")
	fresh := f.enrolIn(t, alice, nil)
	wantCode(t, f.post(t, "/passkey/reauth/options", alice, nil), http.StatusForbidden)
	f.age(t, fresh)
	wantCode(t, f.reauth(t, f.session(t, "u-alice"), fresh, "u-alice"), http.StatusOK)
}

func TestPasskeyWithNoCreationTimeNeverConfirmsAStepUp(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	ms := f.pk.store.(*MemoryPasskeyStore)
	ms.mu.Lock()
	c := ms.creds[string(a.credID)]
	c.CreatedAt = time.Time{}
	ms.creds[string(a.credID)] = c
	ms.mu.Unlock()
	refusedTooNew(t, f.post(t, "/passkey/reauth/options", f.session(t, "u-alice"), nil), "unknown age")
}

// ─── passkey store contract & concurrency cap ───────────────────────────────

func passkeyStoreContract(t *testing.T, s PasskeyStore) {
	t.Helper()
	ctx, at := context.Background(), time.Unix(1_700_000_000, 0).UTC()
	a, b := pkContractSeedAndRead(t, ctx, s, at)
	pkContractRecordUse(t, ctx, s, a, b, at)
	pkContractRenameAndDelete(t, ctx, s, a)
}

func pkContractSeedAndRead(t *testing.T, ctx context.Context, s PasskeyStore, at time.Time) (PasskeyCredential, PasskeyCredential) {
	t.Helper()
	a := PasskeyCredential{ID: []byte{1, 2, 3}, UserID: "u1", PublicKey: []byte{9, 9}, Algorithm: coseAlgES256, SignCount: 4, Name: "Laptop", BackupEligible: true, CreatedAt: at}
	b := PasskeyCredential{ID: []byte{4, 5}, UserID: "u1", PublicKey: []byte{8}, Algorithm: coseAlgEdDSA, CreatedAt: at.Add(time.Second),
		Transports: []string{"hybrid", "internal"}, AAGUID: []byte{0xea, 0x9b, 0x8d, 0x66, 0x4d, 0x01, 0x1d, 0x21, 0x3c, 0xe4, 0xb6, 0xb4, 0x8c, 0xb5, 0x75, 0xd4}}
	c := PasskeyCredential{ID: []byte{6}, UserID: "u2", PublicKey: []byte{7}, Algorithm: coseAlgRS256, CreatedAt: at}
	for _, p := range []PasskeyCredential{a, b, c} {
		pkMust(t, s.AddPasskey(ctx, p, 20))
	}
	pkWantErrIs(t, s.AddPasskey(ctx, PasskeyCredential{ID: a.ID, UserID: "u2", PublicKey: []byte{1}, CreatedAt: at}, 20), ErrPasskeyExists)
	if got, err := s.GetPasskey(ctx, a.ID); err != nil || got.UserID != "u1" || got.SignCount != 4 || !got.BackupEligible || got.Name != "Laptop" ||
		!got.CreatedAt.Equal(at) || !got.LastUsedAt.IsZero() || !bytes.Equal(got.PublicKey, a.PublicKey) {
		t.Fatalf("get: %+v %v", got, err)
	}
	_, err := s.GetPasskey(ctx, []byte{0xee})
	pkWantErrIs(t, err, ErrPasskeyNotFound)
	if list, err := s.ListPasskeys(ctx, "u1"); err != nil || len(list) != 2 || !bytes.Equal(list[0].ID, a.ID) || !bytes.Equal(list[1].ID, b.ID) {
		t.Fatalf("list: %+v %v", list, err)
	}
	return a, b
}

func pkContractRecordUse(t *testing.T, ctx context.Context, s PasskeyStore, a, b PasskeyCredential, at time.Time) {
	t.Helper()
	if ok, err := s.RecordPasskeyUse(ctx, a.ID, 3, 9, true, at); ok || err != nil {
		t.Fatalf("stale CAS wrote: %v %v", ok, err)
	}
	if ok, err := s.RecordPasskeyUse(ctx, a.ID, 4, 9, true, at.Add(time.Hour)); !ok || err != nil {
		t.Fatalf("CAS: %v %v", ok, err)
	}
	if got, _ := s.GetPasskey(ctx, a.ID); got.SignCount != 9 || !got.BackedUp || !got.LastUsedAt.Equal(at.Add(time.Hour)) || got.Transports != nil || got.AAGUID != nil {
		t.Fatalf("after use: %+v", got)
	}
	if got, _ := s.GetPasskey(ctx, b.ID); !slices.Equal(got.Transports, b.Transports) || !bytes.Equal(got.AAGUID, b.AAGUID) {
		t.Fatalf("transports/aaguid round trip: %+v", got)
	}
}

func pkContractRenameAndDelete(t *testing.T, ctx context.Context, s PasskeyStore, a PasskeyCredential) {
	t.Helper()
	if ok, _ := s.RenamePasskey(ctx, "u2", a.ID, "Stolen"); ok {
		t.Fatal("u2 renamed u1's passkey")
	}
	if got, _ := s.GetPasskey(ctx, a.ID); got.Name != a.Name {
		t.Fatalf("refused rename mutated name to %q", got.Name)
	}
	if ok, err := s.RenamePasskey(ctx, "u1", a.ID, "Work laptop"); !ok || err != nil {
		t.Fatalf("rename: %v %v", ok, err)
	}
	if got, _ := s.GetPasskey(ctx, a.ID); got.Name != "Work laptop" {
		t.Fatalf("after rename: %q", got.Name)
	}
	if ok, _ := s.RenamePasskey(ctx, "u1", []byte{0xee}, "x"); ok {
		t.Fatal("renamed missing passkey")
	}
	if ok, _ := s.DeletePasskey(ctx, "u2", a.ID); ok {
		t.Fatal("u2 deleted u1's passkey")
	}
	if ok, err := s.DeletePasskey(ctx, "u1", a.ID); !ok || err != nil {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if n, err := s.DeletePasskeysForUser(ctx, "u1"); n != 1 || err != nil {
		t.Fatalf("delete for user: %d %v", n, err)
	}
	if list, _ := s.ListPasskeys(ctx, "u2"); len(list) != 1 {
		t.Fatalf("u2 lost passkeys: %+v", list)
	}
}

func sqlPasskeyStore(t *testing.T, db *sql.DB) *SQLPasskeyStore {
	t.Helper()
	s, err := NewSQLPasskeyStore(db)
	pkMust(t, err)
	pkMust(t, s.EnsureSchema(context.Background()))
	pkMust(t, s.EnsureSchema(context.Background()))
	return s
}

func TestMemoryPasskeyStoreContract(t *testing.T) { passkeyStoreContract(t, NewMemoryPasskeyStore()) }
func TestSQLitePasskeyStoreContract(t *testing.T) {
	passkeyStoreContract(t, sqlPasskeyStore(t, sqltest.OpenMemory(t)))
}
func TestPostgresPasskeyStoreContract(t *testing.T) {
	passkeyStoreContract(t, sqlPasskeyStore(t, openPGForBattery(t)))
}
func TestSQLPasskeyStoreRefusesBadTable(t *testing.T) {
	_, err := NewSQLPasskeyStore(nil, `x"; DROP TABLE y; --`)
	pkWantErr(t, err, "unsafe table name accepted")
}

func TestSQLitePasskeyStoreUpgradesOldTable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	tokMustExecSQL(t, db, `CREATE TABLE auth_passkeys (id TEXT PRIMARY KEY NOT NULL, user_id TEXT NOT NULL, public_key TEXT NOT NULL, alg BIGINT NOT NULL, sign_count BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL DEFAULT '', backup_eligible INTEGER NOT NULL DEFAULT 0, backed_up INTEGER NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, last_used_at BIGINT NOT NULL DEFAULT 0)`)
	tokMustExecSQL(t, db, `INSERT INTO auth_passkeys (id, user_id, public_key, alg, created_at) VALUES ('AQID', 'u1', 'CQk', -7, 1700000000)`)
	if got, err := sqlPasskeyStore(t, db).GetPasskey(context.Background(), []byte{1, 2, 3}); err != nil || got.UserID != "u1" || got.Transports != nil || got.AAGUID != nil {
		t.Fatalf("old row after upgrade: %+v %v", got, err)
	}
}

func TestAddColumnIfMissingToleratesALostRace(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	tokMustExecSQL(t, db, `CREATE TABLE t (id TEXT)`)
	pkMust(t, addColumnIfMissing(ctx, db, migrate.DialectSQLite, "t", "x", "TEXT NOT NULL DEFAULT ''"))
	_, err := db.Exec(`ALTER TABLE t ADD COLUMN x TEXT NOT NULL DEFAULT ''`)
	pkWantErr(t, err, "SQLite accepted duplicate column")
	pkMust(t, addColumnAfterCheck(ctx, db, "t", "x", "TEXT NOT NULL DEFAULT ''"))
}

func TestAddColumnAfterCheckReportsARealFailure(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	tokMustExecSQL(t, db, `CREATE TABLE t (id TEXT); INSERT INTO t VALUES ('a')`)
	pkWantErr(t, addColumnAfterCheck(ctx, db, "t", "y", "TEXT NOT NULL"), "refused ALTER reported success")
	if has, err := sqliteTableHasColumn(ctx, db, "t", "y"); err != nil || has {
		t.Fatalf("column y after refused ALTER: %v %v", has, err)
	}
}

func TestSQLiteColumnCheckFoldsASCIIOnly(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	tokMustExecSQL(t, db, `CREATE TABLE t (id TEXT, "refresh_leaſe_ms" BIGINT, "Display_Name" TEXT)`)
	if has, _ := sqliteTableHasColumn(ctx, db, "t", "refresh_lease_ms"); has {
		t.Fatal("U+017F spelling counted as ASCII column")
	}
	if has, _ := sqliteTableHasColumn(ctx, db, "t", "display_name"); !has {
		t.Fatal("ASCII case variant did not match column")
	}
}

func pkWantLimitErr(t *testing.T, err error) { pkWantErrIs(t, err, ErrPasskeyLimit) }

func passkeyCapContract(t *testing.T, onRefusal func(*testing.T, error), stores ...PasskeyStore) {
	t.Helper()
	s, ctx, at := stores[0], context.Background(), time.Unix(1_700_000_000, 0).UTC()
	const max, racers = 2, 8
	cred := func(id, user string) PasskeyCredential {
		return PasskeyCredential{ID: []byte(id), UserID: user, PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: at}
	}
	pkMust(t, s.AddPasskey(ctx, cred("first", "capped"), max))
	errs, start := make([]error, racers), make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			<-start
			errs[i] = stores[i%len(stores)].AddPasskey(ctx, cred("race-"+strconv.Itoa(i), "capped"), max)
		})
	}
	close(start)
	wg.Wait()
	stored := 0
	for _, err := range errs {
		if err == nil {
			stored++
		} else if onRefusal != nil {
			onRefusal(t, err)
		}
	}
	list, err := s.ListPasskeys(ctx, "capped")
	pkMust(t, err)
	if stored != 1 || len(list) != max {
		t.Fatalf("%d racers stored, user holds %d passkeys; want 1 and %d", stored, len(list), max)
	}
	pkWantErrIs(t, s.AddPasskey(ctx, cred("late", "capped"), max), ErrPasskeyLimit)
	keepLastContract(t, onRefusal != nil, stores...)
	pkMust(t, s.AddPasskey(ctx, cred("other", "uncapped"), max))
}

func keepLastContract(t *testing.T, strict bool, stores ...PasskeyStore) {
	t.Helper()
	ctx, s := context.Background(), stores[0]
	keepOne(t, s)
	const held = 8
	for i := range held {
		pkMust(t, s.AddPasskey(ctx, PasskeyCredential{ID: []byte("keep-" + strconv.Itoa(i)), UserID: "keeper", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Unix(1_700_000_000, 0)}, held))
	}
	var wg sync.WaitGroup
	start, errs := make(chan struct{}), make([]error, held)
	for i := range held {
		wg.Go(func() {
			<-start
			_, errs[i] = stores[i%len(stores)].(PasskeyLastKeeper).DeletePasskeyButLast(ctx, "keeper", []byte("keep-"+strconv.Itoa(i)))
		})
	}
	close(start)
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if err != nil {
			refused++
			if strict && !errors.Is(err, ErrPasskeyLast) {
				t.Errorf("a refused delete got %v, want ErrPasskeyLast", err)
			}
		}
	}
	if list, err := s.ListPasskeys(ctx, "keeper"); err != nil || len(list) != refused || len(list) == 0 || strict && len(list) != 1 {
		t.Fatalf("%d passkeys left after racing deletes, %d refused: %v", len(list), refused, err)
	}
}

func keepOne(t *testing.T, s PasskeyStore) {
	t.Helper()
	ctx, keeper := context.Background(), s.(PasskeyLastKeeper)
	for _, id := range []string{"one", "two"} {
		pkMust(t, s.AddPasskey(ctx, PasskeyCredential{ID: []byte(id), UserID: "pair", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Unix(1_700_000_000, 0)}, 2))
	}
	for _, c := range []struct {
		user, id string
		gone     bool
		err      error
	}{{"stranger", "one", false, nil}, {"pair", "none", false, nil}, {"pair", "one", true, nil}, {"pair", "two", false, ErrPasskeyLast}} {
		if gone, err := keeper.DeletePasskeyButLast(ctx, c.user, []byte(c.id)); gone != c.gone || !errors.Is(err, c.err) {
			t.Errorf("%s deleting %s: %v %v, want %v %v", c.user, c.id, gone, err, c.gone, c.err)
		}
	}
}

func TestMemoryPasskeyCapUnderRace(t *testing.T) {
	passkeyCapContract(t, pkWantLimitErr, NewMemoryPasskeyStore())
}

func TestSQLitePasskeyCapUnderRace(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "pk.db")+"?_busy_timeout=5000")
	pkMust(t, err)
	t.Cleanup(func() { _ = db.Close() })
	passkeyCapContract(t, nil, sqlPasskeyStore(t, db))
}

func pgCapPool(t *testing.T, setup ...string) (*sql.DB, string) {
	t.Helper()
	dsn, _, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skip("TEST_POSTGRES_DSN not set")
	}
	db, err := sql.Open("postgres", dsn)
	pkMust(t, err)
	const conns = 10
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	var held []*sql.Conn
	for range conns {
		c, err := db.Conn(context.Background())
		pkMust(t, err)
		for _, stmt := range setup {
			_, err = c.ExecContext(context.Background(), stmt)
			pkMust(t, err)
		}
		held = append(held, c)
	}
	for _, c := range held {
		_ = c.Close()
	}
	table := fmt.Sprintf("pk_cap_%d", time.Now().UnixNano())
	pkMust(t, pgCapStore(t, db, table).EnsureSchema(context.Background()))
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + table) })
	return db, table
}

func pgCapStore(t *testing.T, db *sql.DB, table string) *SQLPasskeyStore {
	t.Helper()
	s, err := NewSQLPasskeyStore(db, table)
	pkMust(t, err)
	return s
}

func TestPostgresPasskeyCapUnderRace(t *testing.T) {
	db, table := pgCapPool(t)
	passkeyCapContract(t, pkWantLimitErr, pgCapStore(t, db, table))
}
func TestPostgresPasskeyCapRepeatableRead(t *testing.T) {
	db, table := pgCapPool(t, "SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL REPEATABLE READ")
	passkeyCapContract(t, pkWantLimitErr, pgCapStore(t, db, table))
}
func TestPostgresPasskeyCapTableSpellings(t *testing.T) {
	db, table := pgCapPool(t)
	passkeyCapContract(t, pkWantLimitErr, pgCapStore(t, db, table), pgCapStore(t, db, "public."+table))
}

// ─── CBOR & WebAuthn primitives ─────────────────────────────────────────────

type cborMap [][2]any

func cborHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n <= 0xff:
		return []byte{major<<5 | 24, byte(n)}
	case n <= 0xffff:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
	case n <= 0xffffffff:
		return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
	}
	return binary.BigEndian.AppendUint64([]byte{major<<5 | 27}, n)
}

func cborEnc(v any) []byte {
	switch x := v.(type) {
	case int:
		if x >= 0 {
			return cborHead(0, uint64(x))
		}
		return cborHead(1, uint64(-1-x))
	case []byte:
		return append(cborHead(2, uint64(len(x))), x...)
	case string:
		return append(cborHead(3, uint64(len(x))), x...)
	case []any:
		out := cborHead(4, uint64(len(x)))
		for _, e := range x {
			out = append(out, cborEnc(e)...)
		}
		return out
	case cborMap:
		out := cborHead(5, uint64(len(x)))
		for _, kv := range x {
			out = append(out, append(cborEnc(kv[0]), cborEnc(kv[1])...)...)
		}
		return out
	case bool:
		if x {
			return []byte{0xf5}
		}
		return []byte{0xf4}
	case nil:
		return []byte{0xf6}
	}
	panic(fmt.Sprintf("cborEnc: %T", v))
}

type fakeAuthenticator struct {
	rpID, origin   string
	credID, aaguid []byte
	alg            int64
	signer         crypto.Signer
	count          uint32
	flags          byte
}

func newFakeAuthenticator(t testing.TB, alg int64) *fakeAuthenticator {
	t.Helper()
	var signer crypto.Signer
	var err error
	switch alg {
	case coseAlgES256:
		signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case coseAlgEdDSA:
		_, signer, err = ed25519.GenerateKey(rand.Reader)
	case coseAlgRS256:
		signer, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	pkMust(t, err)
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &fakeAuthenticator{rpID: "example.com", origin: "https://example.com", credID: id, alg: alg, signer: signer, flags: flagUP | flagUV | flagBE | flagBS}
}

func (a *fakeAuthenticator) coseKey() []byte {
	switch pub := a.signer.Public().(type) {
	case *ecdsa.PublicKey:
		raw, _ := pub.Bytes()
		return cborEnc(cborMap{{1, 2}, {3, -7}, {-1, 1}, {-2, raw[1:33]}, {-3, raw[33:]}})
	case ed25519.PublicKey:
		return cborEnc(cborMap{{1, 1}, {3, -8}, {-1, 6}, {-2, []byte(pub)}})
	case *rsa.PublicKey:
		return cborEnc(cborMap{{1, 3}, {3, -257}, {-1, pub.N.Bytes()}, {-2, big.NewInt(int64(pub.E)).Bytes()}})
	}
	panic("unreachable")
}

func (a *fakeAuthenticator) clientData(typ, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": base64.RawURLEncoding.EncodeToString([]byte(challenge)), "origin": a.origin, "crossOrigin": false})
	return b
}

func (a *fakeAuthenticator) authData(flags byte, attested []byte) []byte {
	h := sha256.Sum256([]byte(a.rpID))
	return append(binary.BigEndian.AppendUint32(append(h[:], flags), a.count), attested...)
}

func (a *fakeAuthenticator) register(challenge string) (cdj, att []byte) {
	attested := make([]byte, 16)
	copy(attested, a.aaguid)
	attested = append(append(binary.BigEndian.AppendUint16(attested, uint16(len(a.credID))), a.credID...), a.coseKey()...)
	return a.clientData("webauthn.create", challenge), cborEnc(cborMap{{"fmt", "none"}, {"attStmt", cborMap{}}, {"authData", a.authData(a.flags|flagAT, attested)}})
}

func (a *fakeAuthenticator) assert(challenge string) (cdj, ad, sig []byte) {
	a.count++
	cdj, ad = a.clientData("webauthn.get", challenge), a.authData(a.flags, nil)
	return cdj, ad, a.sign(ad, cdj)
}

func (a *fakeAuthenticator) sign(ad, cdj []byte) []byte {
	ch := sha256.Sum256(cdj)
	msg := append(slices.Clone(ad), ch[:]...)
	var sig []byte
	var err error
	if a.alg == coseAlgEdDSA {
		sig, err = a.signer.Sign(rand.Reader, msg, crypto.Hash(0))
	} else {
		d := sha256.Sum256(msg)
		sig, err = a.signer.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	if err != nil {
		panic(err)
	}
	return sig
}

var testRP = webauthnRP{ID: "example.com", Origins: []string{"https://example.com"}}

func registered(t *testing.T, a *fakeAuthenticator) registrationResult {
	t.Helper()
	_, att := a.register("chal")
	res, err := testRP.verifyAttestation(att, false)
	pkMust(t, err)
	return res
}

func TestCBORDecodesNestedValues(t *testing.T) {
	in := cborEnc(cborMap{{"a", []any{1, -2, "x", []byte{9}}}, {3, true}, {-4, nil}})
	v, n, err := cborDecode(in)
	if err != nil || n != len(in) {
		t.Fatalf("decode: n=%d err=%v", n, err)
	}
	m := v.(map[any]any)
	arr := m["a"].([]any)
	if arr[0] != int64(1) || arr[1] != int64(-2) || arr[2] != "x" || !bytes.Equal(arr[3].([]byte), []byte{9}) || m[int64(3)] != true || m[int64(-4)] != nil {
		t.Fatalf("decoded: %#v", m)
	}
}

func TestCBORRefusesMalformedInput(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty": {}, "truncated bytes": {0x45, 1, 2},
		"huge length": {0x5b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"indefinite":  {0x5f, 0x41, 0x00, 0xff}, "tag": {0xc0, 0x00}, "float": {0xfa, 0, 0, 0, 0},
		"reserved info": {0x1c}, "too deep": append(bytes.Repeat([]byte{0x81}, 20), 0x00),
		"duplicate key": cborEnc(cborMap{{1, 1}, {1, 2}}), "array key": {0xa1, 0x80, 0x00},
		"uint over int64": {0x1b, 0x80, 0, 0, 0, 0, 0, 0, 0}, "bad utf8 text": {0x62, 0xff, 0xfe}, "map count > rest": {0xb8, 0xff, 0x01},
	} {
		_, _, err := cborDecode(in)
		pkWantErr(t, err, name+" decoded without error")
	}
}

func FuzzCBORDecodeNeverPanics(f *testing.F) {
	a := newFakeAuthenticator(f, coseAlgES256)
	_, att := a.register("seed")
	f.Add(att)
	f.Add(a.coseKey())
	f.Fuzz(func(t *testing.T, in []byte) {
		if v, n, err := cborDecode(in); err == nil && (n <= 0 || n > len(in)) {
			t.Fatalf("n=%d for %d bytes (v=%v)", n, len(in), v)
		}
		_, _ = parseAuthData(in, true)
		_, _ = parseCOSEKey(in)
	})
}

func TestRegistrationAcceptsEachAlgorithm(t *testing.T) {
	for _, alg := range []int64{coseAlgES256, coseAlgEdDSA, coseAlgRS256} {
		a := newFakeAuthenticator(t, alg)
		cdj, att := a.register("chal")
		if ch, err := testRP.checkClientData(cdj, "webauthn.create"); err != nil || ch != "chal" {
			t.Fatalf("alg %d client data: %q %v", alg, ch, err)
		}
		if res, err := testRP.verifyAttestation(att, false); err != nil || !bytes.Equal(res.credID, a.credID) || res.alg != alg || !res.backupEligible || !res.backedUp {
			t.Fatalf("alg %d result %+v err=%v", alg, res, err)
		}
	}
}

func TestClientDataRefusals(t *testing.T) {
	a := newFakeAuthenticator(t, coseAlgES256)
	for name, mut := range map[string]func(map[string]any){
		"wrong type":         func(m map[string]any) { m["type"] = "webauthn.get" },
		"foreign origin":     func(m map[string]any) { m["origin"] = "https://evil.example" },
		"origin with path":   func(m map[string]any) { m["origin"] = "https://example.com/" },
		"cross origin":       func(m map[string]any) { m["crossOrigin"] = true },
		"padded challenge":   func(m map[string]any) { m["challenge"] = base64.URLEncoding.EncodeToString([]byte("chal!")) },
		"empty challenge":    func(m map[string]any) { m["challenge"] = "" },
		"challenge not text": func(m map[string]any) { m["challenge"] = 7 },
	} {
		var m map[string]any
		_ = json.Unmarshal(a.clientData("webauthn.create", "chal"), &m)
		mut(m)
		b, _ := json.Marshal(m)
		_, err := testRP.checkClientData(b, "webauthn.create")
		pkWantErr(t, err, name+" accepted")
	}
	_, err := testRP.checkClientData([]byte(`{"type":"webauthn.create","type":"x"}`), "webauthn.create")
	pkWantErr(t, err, "duplicate key accepted")
}

func TestAttestationRefusals(t *testing.T) {
	for name, mut := range map[string]func(*fakeAuthenticator){
		"other rp":       func(a *fakeAuthenticator) { a.rpID = "evil.example" },
		"no user check":  func(a *fakeAuthenticator) { a.flags &^= flagUP },
		"no user verify": func(a *fakeAuthenticator) { a.flags &^= flagUV },
		"BS without BE":  func(a *fakeAuthenticator) { a.flags &^= flagBE },
	} {
		a := newFakeAuthenticator(t, coseAlgES256)
		mut(a)
		_, att := a.register("chal")
		_, err := testRP.verifyAttestation(att, false)
		pkWantErr(t, err, name+" accepted")
	}
	a := newFakeAuthenticator(t, coseAlgES256)
	_, att := a.register("chal")
	_, err := testRP.verifyAttestation(append(slices.Clone(att), 0), false)
	pkWantErr(t, err, "trailing byte accepted")
	_, err = testRP.verifyAttestation(cborEnc(cborMap{{"fmt", "none"}, {"attStmt", cborMap{}}, {"authData", a.authData(a.flags, nil)}}), false)
	pkWantErr(t, err, "authData without attested credential accepted")
}

func pkOversizeModulus(bits int) []byte {
	n := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	return n.SetBit(n, 0, 1).Bytes()
}

func TestCOSEKeyRefusals(t *testing.T) {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	raw, _ := ec.PublicKey.Bytes()
	x, y, offCurve := raw[1:33], raw[33:], slices.Clone(raw[33:])
	offCurve[31] ^= 1
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	large, _ := rsa.GenerateKey(rand.Reader, 2048)
	evenN := new(big.Int).SetBit(large.N, 0, 0).Bytes()
	for name, m := range map[string]cborMap{
		"ES256 off curve":    {{1, 2}, {3, -7}, {-1, 1}, {-2, x}, {-3, offCurve}},
		"ES256 short x":      {{1, 2}, {3, -7}, {-1, 1}, {-2, x[1:]}, {-3, y}},
		"ES256 P-384 curve":  {{1, 2}, {3, -7}, {-1, 2}, {-2, x}, {-3, y}},
		"kty/alg mismatch":   {{1, 1}, {3, -7}, {-1, 1}, {-2, x}, {-3, y}},
		"EdDSA wrong crv":    {{1, 1}, {3, -8}, {-1, 4}, {-2, x}},
		"unknown alg":        {{1, 2}, {3, -35}, {-1, 2}, {-2, x}, {-3, y}},
		"RSA 1024 bits":      {{1, 3}, {3, -257}, {-1, small.N.Bytes()}, {-2, []byte{1, 0, 1}}},
		"RSA even exponent":  {{1, 3}, {3, -257}, {-1, large.N.Bytes()}, {-2, []byte{2}}},
		"missing alg":        {{1, 2}, {-1, 1}, {-2, x}, {-3, y}},
		"RSA past 8192 bits": {{1, 3}, {3, -257}, {-1, pkOversizeModulus(8193)}, {-2, []byte{1, 0, 1}}},
		"RSA even modulus":   {{1, 3}, {3, -257}, {-1, evenN}, {-2, []byte{1, 0, 1}}},
	} {
		_, err := parseCOSEKey(cborEnc(m))
		pkWantErr(t, err, name+" accepted")
	}
}

func TestCOSEKeyAcceptsRSAAtTheCap(t *testing.T) {
	_, err := parseCOSEKey(cborEnc(cborMap{{1, 3}, {3, -257}, {-1, pkOversizeModulus(maxCOSERSABits)}, {-2, []byte{1, 0, 1}}}))
	pkMust(t, err)
}

func TestAssertionVerifiesEachAlgorithm(t *testing.T) {
	for _, alg := range []int64{coseAlgES256, coseAlgEdDSA, coseAlgRS256} {
		a := newFakeAuthenticator(t, alg)
		res := registered(t, a)
		cdj, ad, sig := a.assert("login")
		if got, err := testRP.verifyAssertion(res.publicKey, cdj, ad, sig); err != nil || got.signCount != a.count || !got.backedUp {
			t.Fatalf("alg %d: %+v err=%v", alg, got, err)
		}
	}
}

func TestAssertionRefusals(t *testing.T) {
	a := newFakeAuthenticator(t, coseAlgES256)
	res := registered(t, a)
	cdj, ad, sig := a.assert("login")
	flip := slices.Clone(sig)
	flip[len(flip)-1] ^= 1
	cdj2 := []byte(strings.Replace(string(cdj), `"crossOrigin":false`, `"crossOrigin":false `, 1))
	_, _, otherSig := newFakeAuthenticator(t, coseAlgES256).assert("login")
	for name, c := range map[string][3][]byte{
		"tampered signature": {cdj, ad, flip}, "other key's sig": {cdj, ad, otherSig},
		"client data changed": {cdj2, ad, sig}, "short authData": {cdj, ad[:36], sig},
		"authData extra bytes": {cdj, append(slices.Clone(ad), 0), sig},
	} {
		_, err := testRP.verifyAssertion(res.publicKey, c[0], c[1], c[2])
		pkWantErr(t, err, name+" accepted")
	}
	for name, mut := range map[string]func(*fakeAuthenticator){
		"no user verify": func(a *fakeAuthenticator) { a.flags &^= flagUV },
		"other rp":       func(a *fakeAuthenticator) { a.rpID = "evil.example" },
		"AT on assert":   func(a *fakeAuthenticator) { a.flags |= flagAT },
	} {
		b := *a
		mut(&b)
		c, d, s := b.assert("login")
		_, err := testRP.verifyAssertion(res.publicKey, c, d, s)
		pkWantErr(t, err, name+" accepted")
	}
}

func TestOriginConfigRefusals(t *testing.T) {
	for _, c := range [][2]string{
		{"example.com", "http://example.com"}, {"example.com", "https://notexample.com"},
		{"example.com", "https://example.com/path"}, {"example.com", "https://user@example.com"},
		{"sub.example.com", "https://example.com"}, {"", "https://example.com"}, {"example.com", ""},
	} {
		pkWantErr(t, (webauthnRP{ID: c[0], Origins: []string{c[1]}}).validate(), c[0]+" "+c[1]+" accepted")
	}
	for _, c := range [][2]string{{"example.com", "https://example.com"}, {"example.com", "https://app.example.com:8443"}, {"localhost", "http://localhost:8080"}} {
		pkMust(t, (webauthnRP{ID: c[0], Origins: []string{c[1]}}).validate())
	}
}

// ─── shared helpers & harness for password reset ────────────────────────────

type countingResetTokenStore struct {
	inner     MagicLinkTokenStore
	creations int
}

func (s *countingResetTokenStore) CreateToken(ctx context.Context, email string, ttl time.Duration) (string, error) {
	s.creations++
	return s.inner.CreateToken(ctx, email, ttl)
}
func (s *countingResetTokenStore) RedeemToken(ctx context.Context, token string) (string, error) {
	return s.inner.RedeemToken(ctx, token)
}
func (s *countingResetTokenStore) Cleanup(ctx context.Context) (int, error) {
	return s.inner.Cleanup(ctx)
}

func postForm(r http.Handler, path string, form url.Values, referer string) *httptest.ResponseRecorder {
	var opts []reqOption
	if referer != "" {
		opts = append(opts, withReferer(referer))
	}
	return serveForm(r, path, form, opts...)
}

type resetRig struct {
	*authRig
	store  *hookPasswordUserStore
	sentCh chan sentMail
	user   User
}

func newResetRig(t *testing.T, email string, cfgMod func(*AuthConfig), prMod func(*PasswordResetConfig), extra ...AuthPlugin) *resetRig {
	t.Helper()
	store := newHookPasswordUserStore()
	sentCh := make(chan sentMail, 8)
	mailer := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		sentCh <- sentMail{To: to, Body: body}
		return nil
	}}
	prCfg := PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: mailer}
	if prMod != nil {
		prMod(&prCfg)
	}
	plugins := append([]AuthPlugin{NewCorePlugin(), NewPasswordResetPlugin(prCfg)}, extra...)
	rig := newAuthRig(t, rigUserStore(store), rigPlugins(plugins...), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
		if cfgMod != nil {
			cfgMod(c)
		}
	}))
	return &resetRig{authRig: rig, store: store, sentCh: sentCh, user: rig.seedUser(email, "oldpw123")}
}

func (rr *resetRig) waitMail(t *testing.T) sentMail {
	t.Helper()
	select {
	case m := <-rr.sentCh:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reset mail")
		return sentMail{}
	}
}

func (rr *resetRig) requestToken(t *testing.T, email string) string {
	t.Helper()
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": email}), http.StatusOK)
	tok := extractTokenFromBody(rr.waitMail(t).Body)
	if tok == "" {
		t.Fatal("no token in reset email")
	}
	return tok
}

func (rr *resetRig) resetPW(tok, pw string) *httptest.ResponseRecorder {
	return rr.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": pw})
}

// ─── reset sessions, tokens, siblings & parity ──────────────────────────────

func TestPasswordReset_RevokesExistingSessions(t *testing.T) {
	rr := newResetRig(t, "v@example.com", nil, nil)
	stolen, _ := rr.mintSession(rr.user.GetID())
	_ = mustOK(rr.sessions.Get(context.Background(), stolen.Token))(t)
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusOK)
	if _, err := rr.sessions.Get(context.Background(), stolen.Token); err == nil {
		t.Fatal("stolen session still resolves after password reset")
	}
}

func TestPasswordReset_TokenSurvivesBadPassword(t *testing.T) {
	rr := newResetRig(t, "u@example.com", nil, nil)
	tok := rr.requestToken(t, "u@example.com")
	wantCode(t, rr.resetPW(tok, "short"), http.StatusBadRequest)
	wantCode(t, rr.resetPW(tok, "brandnewpw1"), http.StatusOK)
	if w := rr.resetPW(tok, "anotherpw12"); w.Code == http.StatusOK {
		t.Fatal("token replay succeeded after completion")
	}
}

func TestSessionStores_ImplementUserPurge(t *testing.T) {
	if _, ok := any((*MemorySessionStore)(nil)).(SessionUserPurger); !ok {
		t.Fatal("*MemorySessionStore must implement SessionUserPurger")
	}
	if _, ok := any((*EntitySessionStore)(nil)).(SessionUserPurger); !ok {
		t.Fatal("*EntitySessionStore must implement SessionUserPurger")
	}
}

func TestPasswordReset_KillsSiblingTokens(t *testing.T) {
	rr := newResetRig(t, "s@example.com", func(c *AuthConfig) {
		c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
	}, nil)
	leaked, fresh := rr.requestToken(t, "s@example.com"), rr.requestToken(t, "s@example.com")
	if leaked == fresh {
		t.Fatal("two forgot-password requests minted the same token")
	}
	wantCode(t, rr.resetPW(fresh, "firstnewpw1"), http.StatusOK)
	_, hashAfter, err := rr.store.FindByEmail(context.Background(), "s@example.com")
	mustNoErr(t, err)
	wantCode(t, rr.resetPW(leaked, "secondnewpw2"), http.StatusUnauthorized)
	if _, hashNow, _ := rr.store.FindByEmail(context.Background(), "s@example.com"); hashNow != hashAfter {
		t.Error("SECURITY: [reset-sibling-tokens] stale token changed password after reset")
	}
}

func TestForgotPasswordBranchWorkParity(t *testing.T) {
	tokens := &countingResetTokenStore{inner: NewMemoryMagicLinkTokenStore()}
	var sends atomic.Int64
	sent := make(chan struct{}, 4)
	mailer := &recordingMailer{onSend: func(context.Context, string, string) error {
		sends.Add(1)
		select {
		case sent <- struct{}{}:
		default:
		}
		return nil
	}}
	rr := newResetRig(t, "known@example.com", nil, func(c *PasswordResetConfig) { c.TokenStore, c.EmailSender = tokens, mailer })
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "known@example.com"}), http.StatusOK)
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("known reset email was not delivered")
	}
	knownMints, knownSends := tokens.creations, sends.Load()
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "nobody@example.com"}), http.StatusOK)
	unknownMints, unknownSends := tokens.creations-knownMints, sends.Load()-knownSends
	if unknownMints != knownMints {
		t.Errorf("SECURITY: [forgot-branch-parity] known=%d vs unknown=%d token-store ops", knownMints, unknownMints)
	}
	if unknownSends != 0 || knownSends == 0 {
		t.Errorf("SECURITY: [forgot-branch-parity] knownSends=%d unknownSends=%d", knownSends, unknownSends)
	}
}

// ─── async delivery, shutdown, queue backpressure, send logging ─────────────

func TestForgotPasswordReturnsBeforeEmailDelivery(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	mailer := &recordingMailer{onSend: func(ctx context.Context, _, _ string) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	rr := newResetRig(t, "known@example.com", nil, func(c *PasswordResetConfig) { c.EmailSender = mailer })
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rr.postJSON("/auth/forgot-password", map[string]string{"email": "known@example.com"}) }()
	select {
	case w := <-done:
		wantCode(t, w, http.StatusOK)
	case <-time.After(500 * time.Millisecond):
		close(release)
		<-done
		t.Fatal("forgot-password waited for email provider")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("reset email was not delivered")
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- rr.mgr.OnStop(stopCtx) }()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("OnStop = %v, want DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnStop hung on stuck send")
	}
	close(release)
}

func TestPasswordResetDeliveryRefusedAfterStop(t *testing.T) {
	mailer := &recordingMailer{}
	p := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: mailer})
	mustNoErr(t, p.OnStop(context.Background()))
	p.queueResetEmail(context.Background(), "late@example.com", "http://localhost/reset")
	p.delivery.mu.Lock()
	started, queued := p.delivery.started, len(p.delivery.queue)
	p.delivery.mu.Unlock()
	if started || queued != 0 || mailer.count() != 0 {
		t.Fatalf("delivery after stop: started=%v queued=%d sends=%d", started, queued, mailer.count())
	}
}

func TestPasswordResetDeliveryDroppedWhenQueueFull(t *testing.T) {
	p := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: &recordingMailer{}})
	p.delivery.queue, p.delivery.started = make(chan mailJob, 1), true
	p.delivery.ctx, p.delivery.cancel = context.WithCancel(context.Background())
	defer p.delivery.cancel()

	p.queueResetEmail(context.Background(), "a@example.com", "http://localhost/reset?a")
	done := make(chan struct{})
	go func() {
		p.queueResetEmail(context.Background(), "b@example.com", "http://localhost/reset?b")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		<-p.delivery.queue
		t.Fatal("queueResetEmail blocked on full delivery queue")
	}
	if len(p.delivery.queue) != 1 || (<-p.delivery.queue).emailHash != hashedIdentifier("a@example.com") {
		t.Fatal("delivery queue did not keep only the first request")
	}
}

type resetLogCapture struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{}
}

func (c *resetLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	n, err := c.buf.Write(p)
	c.mu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
	return n, err
}

func (c *resetLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestReset_FailingSenderIsLogged(t *testing.T) {
	capture := &resetLogCapture{notify: make(chan struct{}, 4)}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(capture, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	rr := newResetRig(t, "rl@example.com", nil, func(c *PasswordResetConfig) {
		c.EmailSender = &recordingMailer{sendErr: errors.New("smtp delivery down")}
	})
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "rl@example.com"}), http.StatusOK)
	deadline := time.After(time.Second)
	for !strings.Contains(capture.String(), "password-reset email send failed") {
		select {
		case <-capture.notify:
		case <-deadline:
			t.Fatalf("failing sender not logged; got: %q", capture.String())
		}
	}
}

// ─── HTML reset forms & LinkPath validation ─────────────────────────────────

func TestPasswordResetHTMLForms(t *testing.T) {
	rr := newResetRig(t, "a@example.com", nil, func(c *PasswordResetConfig) { c.LinkPath = "/reset-password" })
	for _, addr := range []string{"a@example.com", "nobody@example.com"} {
		w := postForm(rr.router, "/auth/forgot-password", url.Values{"email": {addr}, "next": {"/forgot-password?sent=1"}}, "")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/forgot-password?sent=1" {
			t.Fatalf("forgot form for %s: %d Location=%q", addr, w.Code, w.Header().Get("Location"))
		}
	}
	body := rr.waitMail(t).Body
	if !strings.Contains(body, "http://localhost/reset-password?token=") {
		t.Fatalf("mail does not link to LinkPath: %q", body)
	}
	tok := extractTokenFromBody(body)
	bad := postForm(rr.router, "/auth/reset-password", url.Values{"token": {"nope"}, "password": {"brandnewpw1"}}, "http://example.com/reset-password?token=nope")
	if bad.Code != http.StatusSeeOther || !strings.HasPrefix(bad.Header().Get("Location"), "/reset-password?error=") {
		t.Errorf("bad token: %d Location=%q", bad.Code, bad.Header().Get("Location"))
	}
	ok := postForm(rr.router, "/auth/reset-password", url.Values{"token": {tok}, "password": {"brandnewpw1"}, "next": {"/login?reset=1"}}, "")
	if ok.Code != http.StatusSeeOther || ok.Header().Get("Location") != "/login?reset=1" || !verifyPassword("brandnewpw1", rr.store.users["a@example.com"].hash) {
		t.Fatalf("reset form failed: %d Location=%q", ok.Code, ok.Header().Get("Location"))
	}
}

func TestPasswordResetLinkPathMustBeAPath(t *testing.T) {
	for _, bad := range []string{"https://evil.example/r", "//evil.example/r", "/r?x=1", "reset"} {
		mgr := New(AuthConfig{UserStore: newHookPasswordUserStore(), DevMode: true})
		mgr.Use(NewCorePlugin())
		mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", LinkPath: bad}))
		if err := mgr.Init(nil); err == nil {
			t.Errorf("LinkPath %q was accepted", bad)
		}
	}
}

// ─── purge failures, API token revocation, OAuth unlink on reset ────────────

func TestResetPurgeFailStillRevokes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	stolen := f.session(t, "u-alice")
	f.pk.store = failingPurgeStore{f.pk.store}
	wantCode(t, f.do(t, "POST", "/forgot-password", "", map[string]string{"email": "alice@example.com"}), http.StatusOK)
	_, mail := f.mail.snapshot()
	wantCode(t, f.do(t, "POST", "/reset-password", "", map[string]string{"token": extractTokenFromBody(mail), "password": "brandnewpw1"}), http.StatusInternalServerError)
	if sess, err := f.mgr.SessionStore().Get(context.Background(), stolen); err == nil && sess != nil {
		t.Fatal("session survived failed passkey purge")
	}
}

func TestResetFailsIfSiblingPurgeFails(t *testing.T) {
	mintPair := func(t *testing.T, store MagicLinkTokenStore) (*purgeHarness, string, string) {
		t.Helper()
		h := newPurgeHarness(t, "m@example.com", nil)
		h.reset.store = store
		return h, mustOK(createPurposeToken(context.Background(), store, purposeReset, h.user.ID, time.Hour))(t),
			mustOK(createPurposeToken(context.Background(), store, purposeReset, h.user.ID, time.Hour))(t)
	}
	t.Run("store purges", func(t *testing.T) {
		h, stale, used := mintPair(t, NewMemoryMagicLinkTokenStore())
		if code := h.post(t, "/auth/reset-password", map[string]string{"token": used, "password": "brandnewpw1"}, ""); code != http.StatusOK {
			t.Fatalf("reset = %d, want 200", code)
		}
		if _, err := h.reset.store.RedeemToken(context.Background(), stale); err == nil {
			t.Fatal("sibling reset link survived reset")
		}
	})
	t.Run("store cannot purge", func(t *testing.T) {
		down := newHookTokenStore()
		down.onDeletePayload = func(context.Context, string) (int, error) { return 0, errors.New("purge down") }
		h, _, used := mintPair(t, down)
		if code := h.post(t, "/auth/reset-password", map[string]string{"token": used, "password": "brandnewpw1"}, ""); code != http.StatusInternalServerError {
			t.Fatalf("SECURITY: reset with failed sibling purge answered %d, want 500", code)
		}
	})
}

type failingListTokens struct{ APITokenStore }

func (failingListTokens) List(context.Context, string, string) ([]APIToken, error) {
	return nil, errors.New("db down")
}

func TestPasswordResetRevokesAPITokens(t *testing.T) {
	ctx := context.Background()
	tokens := mustOK(NewSQLAPITokenStore(sqltest.OpenMemory(t)))(t)
	rr := newResetRig(t, "v@example.com", nil, nil, NewTokensPlugin(tokens))
	_, stolen, err := IssueToken(ctx, tokens, TokenSpec{Name: "x", OwnerKind: "user", OwnerID: rr.user.GetID(), Scopes: []string{"a:read"}})
	mustNoErr(t, err)
	_, other, err := IssueToken(ctx, tokens, TokenSpec{Name: "y", OwnerKind: "user", OwnerID: "u-other", Scopes: []string{"a:read"}})
	mustNoErr(t, err)
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusOK)

	live := func(owner, id string) bool {
		for _, x := range mustOK(tokens.List(ctx, "user", owner))(t) {
			if x.ID == id {
				return x.RevokedAt == nil
			}
		}
		t.Fatalf("token %s missing", id)
		return false
	}
	if live(rr.user.GetID(), stolen.ID) || !live("u-other", other.ID) {
		t.Fatal("API token revocation mismatch after password reset")
	}
}

func TestPasswordResetFailsIfTokensStay(t *testing.T) {
	tokens := mustOK(NewSQLAPITokenStore(sqltest.OpenMemory(t)))(t)
	rr := newResetRig(t, "v@example.com", nil, nil, NewTokensPlugin(failingListTokens{tokens}))
	_ = rr.store.MarkEmailVerified(context.Background(), rr.user.GetID())
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusInternalServerError)
}

func TestResetUnlinksOAuthOnVerified(t *testing.T) {
	c := newClaimRig(t)
	uid, code := c.oauth("google")
	if uid == "" || !c.verified(uid) || !c.linked(uid, "google") {
		t.Fatalf("google sign-in setup failed: uid=%q code=%d", uid, code)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if c.linked(uid, "google") {
		t.Fatal("google link survived reset of verified account")
	}
	if to, notice := c.resets.snapshot(); to != "victim@example.com" || strings.Contains(notice, "token=") || !strings.Contains(notice, "google") { // not-a-secret: asserts notice carries no reset link
		t.Fatalf("unexpected confirmation mail: to=%q body=%q", to, notice)
	}
}

type listHookUsers struct {
	*EntityUserStore
	once sync.Once
	hook func()
}

func (h *listHookUsers) ListAccounts(ctx context.Context, userID string) ([]Account, error) {
	if h.hook != nil {
		h.once.Do(h.hook)
	}
	return h.EntityUserStore.ListAccounts(ctx, userID)
}

func TestResetRevokesIdPSessionMidUnlink(t *testing.T) {
	var hooked *listHookUsers
	c := newClaimRig(t, func(s *EntityUserStore) UserStore {
		hooked = &listHookUsers{EntityUserStore: s}
		return hooked
	})
	uid, code := c.oauth("google")
	if uid == "" {
		t.Fatalf("google sign-in: code %d", code)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	fired := false
	hooked.hook = func() {
		fired = true
		_ = mustOK(c.mgr.SessionStore().Create(context.Background(), uid, time.Hour))(t)
	}
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if !fired {
		t.Fatal("reset never listed OAuth links")
	}
	if n := liveSessions(t, c, "victim@example.com"); n != 0 {
		t.Fatalf("SECURITY: %d session(s) minted during unlink survived reset", n)
	}
}

func TestPasskeyAttrsCarryTheMarkersTheModulesRead(t *testing.T) {
	id := []byte{0xfb, 0xff, 0xbf}
	for _, c := range []struct {
		marker string
		got    map[string]string
		want   map[string]string
	}{
		{"data-passkey-autofill", PasskeyAutofillAttrs("/auth"), map[string]string{"data-passkey-autofill": "/auth"}},
		{"data-passkey-upgrade", PasskeyUpgradeAttrs("/auth"), map[string]string{"data-passkey-upgrade": "/auth"}},
		{"data-passkey-rename", PasskeyRenameAttrs("/auth", id), map[string]string{"data-passkey-rename": "/auth", "data-passkey-id": "-_-_", "hidden": ""}},
		{"data-passkey-reauth", PasskeyReauthAttrs("/auth"), map[string]string{"data-passkey-reauth": "/auth", "hidden": ""}},
		{"data-passkey-list", PasskeyListAttrs("/auth"), map[string]string{"data-passkey-list": "/auth"}},
		{"data-passkey-login", PasskeyLoginAttrs("/auth"), map[string]string{"data-passkey-login": "/auth", "hidden": ""}},
		{"data-passkey-next", PasskeyNextAttrs("/home"), map[string]string{"data-passkey-next": "/home"}},
		{"data-passkey-register", PasskeyRegisterAttrs("/auth"), map[string]string{"data-passkey-register": "/auth", "hidden": ""}},
		{"data-passkey-name", PasskeyNameAttrs(), map[string]string{"data-passkey-name": ""}},
		{"data-passkey-delete", PasskeyDeleteAttrs("/auth", id), map[string]string{"data-passkey-delete": "/auth", "data-passkey-id": "-_-_", "hidden": ""}},
	} {
		if fmt.Sprint(c.got) != fmt.Sprint(c.want) || !strings.Contains(passkeyJS+passkeyManageJS, c.marker) {
			t.Errorf("%s: attrs %v, want %v; read by a passkey module: %v", c.marker, c.got, c.want, strings.Contains(passkeyJS+passkeyManageJS, c.marker))
		}
	}
}

func TestMemoryStoresNamesEachPluginsVolatileState(t *testing.T) {
	durableTokens := struct{ MagicLinkTokenStore }{}
	for name, c := range map[string]struct{ got, want []string }{
		"passkey defaults":      {(&PasskeyPlugin{}).memoryStores(), []string{"passkeys", "passkey challenges"}},
		"passkey memory stores": {(&PasskeyPlugin{config: PasskeyConfig{Store: NewMemoryPasskeyStore(), ChallengeStore: NewMemoryMagicLinkTokenStore()}}).memoryStores(), []string{"passkeys", "passkey challenges"}},
		"passkey durable":       {(&PasskeyPlugin{config: PasskeyConfig{Store: struct{ PasskeyStore }{}, ChallengeStore: durableTokens}}).memoryStores(), nil},
		"2fa default":           {(&TwoFAPlugin{}).memoryStores(), []string{"2FA enrollments"}},
		"2fa durable":           {(&TwoFAPlugin{config: TwoFAConfig{Store: struct{ TwoFAStore }{}}}).memoryStores(), nil},
		"verification default":  {(&EmailVerificationPlugin{}).memoryStores(), []string{"email verification tokens"}},
		"verification durable":  {(&EmailVerificationPlugin{store: durableTokens}).memoryStores(), nil},
		"reset default":         {(&PasswordResetPlugin{}).memoryStores(), []string{"password reset tokens"}},
		"reset durable":         {(&PasswordResetPlugin{store: durableTokens}).memoryStores(), nil},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: memoryStores = %q, want %q", name, c.got, c.want)
		}
	}
}

func TestWebAuthnDecodingNamesTheMalformedPart(t *testing.T) {
	fmtNone := "\x63fmt\x64none"
	for want, raw := range map[string]string{
		"attestation object: cbor: truncated":          "\x18",
		"attestation object: trailing bytes":           "\xa0\x00",
		"attestation object is not a map":              "\x01",
		"attestation object: fmt is not text":          "\xa0",
		"attestation object: attStmt is not a map":     "\xa1" + fmtNone,
		"attestation object: authData is not bytes":    "\xa2" + fmtNone + "\x67attStmt\xa0",
		"attestation object: cbor: tags are not":       "\xc0\x00",
		"attestation object: cbor: unsupported simple": "\xa1\x63fmt\xf7",
	} {
		if res, err := (webauthnRP{}).verifyAttestation([]byte(raw), false); err == nil || !strings.HasPrefix(err.Error(), want) || res.credID != nil {
			t.Errorf("verifyAttestation(%x) = %+v, %v; want %q", raw, res, err, want)
		}
	}
	for want, raw := range map[string]string{"COSE key: cbor: truncated": "\xa1\x01", "COSE key: trailing bytes": "\xa0\x00", "COSE key is not a map": "\x80"} {
		if key, err := parseCOSEKey([]byte(raw)); err == nil || err.Error() != want || key.pub != nil {
			t.Errorf("parseCOSEKey(%x) = %+v, %v; want %q", raw, key, err, want)
		}
	}
	for raw, want := range map[string]any{"\xf4": false, "\xf5": true, "\xf6": nil} {
		if got, n, err := cborDecode([]byte(raw)); err != nil || n != 1 || got != want {
			t.Errorf("cborDecode(%x) = %v, %d, %v", raw, got, n, err)
		}
	}
}
