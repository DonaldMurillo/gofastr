package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ─── password hashing: bcrypt, argon2, strength, timing & custom hashers ────

var fastArgon2 = Argon2Hasher{Time: 1, Memory: 8 * 1024, Threads: 1}

func withDefaultHasher(t *testing.T, h PasswordHasher) {
	t.Helper()
	orig := DefaultHasher
	DefaultHasher = h
	t.Cleanup(func() { DefaultHasher = orig })
}

func phcAlgoPrefix(hash string) string {
	if end := strings.Index(hash[1:], "$"); end >= 0 {
		return hash[:end+2]
	}
	return hash
}

func TestArgon2_HashAndVerify(t *testing.T) {
	h := Argon2Hasher{}
	hash := mustOK(h.Hash("super-secret-123!"))(t)
	if !strings.HasPrefix(hash, "$argon2id$") || !h.Verify("super-secret-123!", hash) || h.Verify("wrong-password", hash) {
		t.Errorf("SECURITY: Argon2 hash/verify failed for %q", hash)
	}
}

func TestArgon2_DifferentSaltPerHash(t *testing.T) {
	h := Argon2Hasher{}
	if a, _ := h.Hash("same-password"); a == mustOK(h.Hash("same-password"))(t) {
		t.Error("SECURITY: identical argon2 hashes for same password")
	}
}

func TestArgon2_RejectsEmpty(t *testing.T) {
	if _, err := (Argon2Hasher{}).Hash(""); err == nil {
		t.Error("Argon2Hasher.Hash(\"\") must fail")
	}
}

func TestCheckPassword_AutoDetectsArgon2(t *testing.T) {
	if !CheckPassword("migrate-me", mustOK((Argon2Hasher{}).Hash("migrate-me"))(t)) {
		t.Error("CheckPassword did not verify argon2id hash")
	}
	if !CheckPassword("bcrypt-still-works", mustOK(HashPassword("bcrypt-still-works"))(t)) {
		t.Error("bcrypt verification regressed")
	}
}

func TestDefaultHasherArgon2OptIn(t *testing.T) {
	withDefaultHasher(t, Argon2Hasher{})
	hash := mustOK(HashPassword("opt-in-test"))(t)
	if !strings.HasPrefix(hash, "$argon2id$") || !CheckPassword("opt-in-test", hash) {
		t.Errorf("Argon2 opt-in failed: %q", hash)
	}
}

func TestArgon2_VerifyRejectsResourceExhaustionParams(t *testing.T) {
	enc := base64.RawStdEncoding.EncodeToString
	malicious := "$argon2id$v=19$m=4294967295,t=1,p=1$" +
		enc([]byte("1234567890123456")) + "$" + enc([]byte("12345678901234567890123456789012"))
	start := time.Now()
	if (Argon2Hasher{}).Verify("any-password", malicious) || time.Since(start) > time.Second {
		t.Errorf("SECURITY: hostile argon2 hash accepted or slow (%v)", time.Since(start))
	}
}

func TestPassword_HashIsBcrypt(t *testing.T) {
	if hash := mustOK(HashPassword("testpassword123"))(t); len(hash) < 10 || (hash[:4] != "$2a$" && hash[:4] != "$2b$") {
		t.Errorf("SECURITY: [password] unexpected bcrypt hash %q", hash)
	}
}

func TestPassword_HashDiffersFromPlaintext(t *testing.T) {
	if hash := mustOK(HashPassword("mysecretpassword"))(t); hash == "mysecretpassword" {
		t.Error("SECURITY: [password] hash equals plaintext")
	}
}

func TestPassword_CheckPasswordCorrect(t *testing.T) {
	if !CheckPassword("correcthorsebatterystaple", mustOK(HashPassword("correcthorsebatterystaple"))(t)) {
		t.Error("CheckPassword failed for correct password")
	}
}

func TestPassword_CheckPasswordWrong(t *testing.T) {
	if CheckPassword("wrongpassword", mustOK(HashPassword("correcthorsebatterystaple"))(t)) {
		t.Error("SECURITY: [password] CheckPassword accepted wrong password")
	}
}

func TestPassword_DifferentHashesForSamePassword(t *testing.T) {
	if mustOK(HashPassword("samepassword"))(t) == mustOK(HashPassword("samepassword"))(t) {
		t.Error("SECURITY: [password] identical hashes for same password")
	}
}

func TestPassword_EmptyPasswordRejected(t *testing.T) {
	if _, err := HashPassword(""); err == nil {
		t.Error("SECURITY: [password] HashPassword(\"\") returned no error")
	}
}

func TestPassword_ShortPasswordRejectedByStrengthCheck(t *testing.T) {
	if ValidatePasswordStrength("abc") == nil || ValidatePasswordStrength("") == nil {
		t.Error("SECURITY: [password] accepted short/empty password")
	}
	mustNoErr(t, ValidatePasswordStrength("hunter222"))
}

func TestPassword_VeryLongPasswordHandled(t *testing.T) {
	pwA, pwB := strings.Repeat("a", 72)+"AAAAA", strings.Repeat("a", 72)+"BBBBB"
	hashA := mustOK(HashPassword(pwA))(t)
	if !CheckPassword(pwA, hashA) || CheckPassword(pwB, hashA) {
		t.Error("SECURITY: [password] long password truncation mismatch")
	}
}

func TestTiming_DummyHashExists(t *testing.T) {
	if dummyBcryptHash == "" || (dummyBcryptHash[:4] != "$2a$" && dummyBcryptHash[:4] != "$2b$") {
		t.Errorf("SECURITY: [timing] invalid dummyBcryptHash %q", dummyBcryptHash)
	}
}

func TestTiming_PlaceholderHashExists(t *testing.T) {
	if passwordPlaceholderHash == "" || CheckPassword("password", passwordPlaceholderHash) || CheckPassword("password123", passwordPlaceholderHash) {
		t.Error("SECURITY: [timing] invalid placeholder hash")
	}
}

func TestLoginDummyHashTracksDefaultHasher(t *testing.T) {
	withDefaultHasher(t, Argon2Hasher{})
	configured := mustOK(HashPassword("probe-password-1"))(t)
	if !strings.HasPrefix(configured, "$argon2id$") {
		t.Fatalf("probe hash = %q", configured)
	}
	if burned := dummyHashFor(DefaultHasher); !strings.HasPrefix(burned, "$argon2id$") {
		t.Errorf("SECURITY: [dummy-hash-algo] dummy=%q real=%q", phcAlgoPrefix(burned), phcAlgoPrefix(configured))
	}
}

func TestPasswordlessPlaceholderTracksDefaultHasher(t *testing.T) {
	withDefaultHasher(t, fastArgon2)
	if !strings.HasPrefix(placeholderPasswordHash(), "$argon2id$") || !strings.HasPrefix(mustOK(newPlaceholderHash())(t), "$argon2id$") {
		t.Error("placeholder did not track argon2 default")
	}
	ctx := context.Background()
	users := NewEntityUserStore(sqltest.OpenMemory(t), "users")
	mustNoErr(t, users.EnsureSchema(ctx))
	u := mustOK(users.CreateUserNoPassword(ctx, "oauth@example.com", nil))(t)
	_, stored, err := users.FindByEmail(ctx, "oauth@example.com")
	mustNoErr(t, err)
	if !strings.HasPrefix(stored, "$argon2id$") || CheckPassword("anything", stored) {
		t.Fatalf("SECURITY: [timing] CreateUserNoPassword stored %q", phcAlgoPrefix(stored))
	}
	mustNoErr(t, users.ClearPassword(ctx, u.GetID()))
	if _, cleared, _ := users.FindByEmail(ctx, "oauth@example.com"); !strings.HasPrefix(cleared, "$argon2id$") || cleared == stored {
		t.Errorf("ClearPassword wrote invalid placeholder: %q", phcAlgoPrefix(cleared))
	}
}

type pepperHasher struct {
	pepper   string
	verifies *atomic.Int64
}

func (h pepperHasher) Hash(pw string) (string, error) { return BcryptHasher{}.Hash(h.pepper + pw) }
func (h pepperHasher) Verify(pw, hash string) bool {
	if h.verifies != nil {
		h.verifies.Add(1)
	}
	return BcryptHasher{}.Verify(h.pepper+pw, hash)
}

type shaHasher struct{}

func (shaHasher) Hash(pw string) (string, error) {
	sum := sha256.Sum256([]byte("salt:" + pw))
	return "$test-sha$" + hex.EncodeToString(sum[:]), nil
}
func (h shaHasher) Verify(pw, hash string) bool { want, _ := h.Hash(pw); return want == hash }

func TestVerifyPasswordConsultsCustomDefaultHasher(t *testing.T) {
	var calls atomic.Int64
	for _, h := range []PasswordHasher{pepperHasher{pepper: "p3pp3r", verifies: &calls}, shaHasher{}} {
		withDefaultHasher(t, h)
		hash := mustOK(HashPassword("correct horse"))(t)
		if !verifyPassword("correct horse", hash) || verifyPassword("wrong horse", hash) {
			t.Errorf("%T: verifyPassword round-trip failed", h)
		}
	}
	withDefaultHasher(t, pepperHasher{pepper: "p3pp3r", verifies: &calls})
	before := calls.Load()
	_ = verifyPassword("guess", dummyHashFor(DefaultHasher))
	if calls.Load() == before {
		t.Error("SECURITY: [timing] not-found dummy never reached custom Verify")
	}
	if !verifyPassword("legacy-pass", mustOK(BcryptHasher{}.Hash("legacy-pass"))(t)) || !verifyPassword("argon-pass", mustOK(fastArgon2.Hash("argon-pass"))(t)) {
		t.Error("legacy hash failed under custom DefaultHasher")
	}
	withDefaultHasher(t, BcryptHasher{})
	if verifyPassword("pw-with-pepper", mustOK(pepperHasher{pepper: "p3pp3r"}.Hash("pw-with-pepper"))(t)) {
		t.Error("peppered hash verified under bare bcrypt")
	}
}

func TestArgon2HashRefusesParamsVerifyRefuses(t *testing.T) {
	for name, h := range map[string]Argon2Hasher{
		"threads": {Time: 1, Memory: 8 * 1024, Threads: maxArgon2Threads + 1},
		"time":    {Time: maxArgon2Time + 1, Memory: 8 * 1024, Threads: 1},
		"keylen":  {Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: maxArgon2KeyLen + 1},
		"memory":  {Time: 1, Memory: maxArgon2MemoryKiB + 1, Threads: 1},
	} {
		if hash, err := h.Hash("pw-123456"); err == nil {
			t.Errorf("%s: Hash accepted out-of-cap params (%q, verify=%v)", name, phcAlgoPrefix(hash), h.Verify("pw-123456", hash))
		}
	}
	h := Argon2Hasher{Time: 1, Memory: 8 * 1024, Threads: maxArgon2Threads, KeyLen: maxArgon2KeyLen}
	if !h.Verify("pw-123456", mustOK(h.Hash("pw-123456"))(t)) {
		t.Fatal("hash at caps failed to verify")
	}
}

func TestPasswordFloorCountsCharacters(t *testing.T) {
	for _, short := range []string{"🔑🔑", "ñandú12", "пароль1"} {
		if err := ValidatePasswordStrength(short); !errors.Is(err, ErrPasswordTooShort) {
			t.Errorf("ValidatePasswordStrength(%q) = %v, want ErrPasswordTooShort", short, err)
		}
	}
	for _, ok := range []string{"ñandúes1", "hunter22", "🔑🔑🔑🔑🔑🔑🔑🔑"} {
		mustNoErr(t, ValidatePasswordStrength(ok))
	}
}

type countingHasher struct{ calls *int }

func (h countingHasher) Hash(p string) (string, error) { *h.calls++; return BcryptHasher{}.Hash(p) }
func (h countingHasher) Verify(p, hash string) bool    { return BcryptHasher{}.Verify(p, hash) }

func TestCustomHasherDummyCachedOnce(t *testing.T) {
	withDefaultBcryptCost(t)
	n := 0
	if a, b := dummyHashFor(countingHasher{calls: &n}), dummyHashFor(countingHasher{calls: new(int)}); a != b || n != 1 {
		t.Errorf("dummy derived %d times (same=%v), want 1", n, a == b)
	}
}

type recursingHasher struct{ depth *atomic.Int64 }

func (h recursingHasher) Hash(p string) (string, error) { return BcryptHasher{}.Hash(p) }
func (h recursingHasher) Verify(p, hash string) bool {
	if h.depth.Add(1) > 3 {
		return false
	}
	return CheckPassword(p, hash)
}

func TestCustomVerifyCallingCheckPasswordDoesNotRecurse(t *testing.T) {
	withDefaultBcryptCost(t)
	var depth atomic.Int64
	withDefaultHasher(t, recursingHasher{depth: &depth})
	if !verifyPassword("pw-12345678", mustOK(HashPassword("pw-12345678"))(t)) || depth.Load() != 1 {
		t.Errorf("SECURITY: custom Verify depth=%d, want 1", depth.Load())
	}
}

// ─── password change harness, rules, 2FA, rate limit, races ─────────────────

type changeHarness struct {
	mgr    *AuthManager
	r      *router.Router
	store  *hookPasswordUserStore
	sender *recordingMailer
	sentCh chan sentMail
	user   *BasicUser
	sess   *Session
}

func newChangeHarness(t *testing.T, tune func(*AuthConfig)) *changeHarness {
	t.Helper()
	store := newHookPasswordUserStore()
	sentCh := make(chan sentMail, 8)
	sender := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		sentCh <- sentMail{To: to, Body: body}
		return nil
	}}
	rig := newAuthRig(t, rigCore(), rigUserStore(store),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
			if tune != nil {
				tune(c)
			}
		}),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: sender})),
	)
	hash, _ := HashPassword("oldpw123")
	user := &BasicUser{ID: "u-1", Email: "a@example.com", Roles: []string{"user"}}
	entry := &storeEntry{user: user, hash: hash, passwordSet: true}
	store.users["a@example.com"], store.byID[user.ID] = entry, entry
	sess, _ := rig.mintSession(user.ID)
	return &changeHarness{mgr: rig.mgr, r: rig.router, store: store, sender: sender, sentCh: sentCh, user: user, sess: sess}
}

func (h *changeHarness) change(token string, body map[string]string) *httptest.ResponseRecorder {
	var opts []reqOption
	if token != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: token}))
	}
	return serveJSON(h.r, http.MethodPost, "/auth/password", body, opts...)
}

func (h *changeHarness) changePW(token, cur, next string) *httptest.ResponseRecorder {
	return h.change(token, map[string]string{"current_password": cur, "password": next})
}

func (h *changeHarness) changeWith(ctx context.Context, body map[string]string) *httptest.ResponseRecorder {
	return serveJSON(h.r, http.MethodPost, "/auth/password", body,
		withCookie(&http.Cookie{Name: "session_id", Value: h.sess.Token}),
		withCtx(func(context.Context) context.Context { return ctx }))
}

func (h *changeHarness) reset(t *testing.T, password string) *httptest.ResponseRecorder {
	t.Helper()
	p, _ := h.mgr.Plugin("password-reset")
	tok := mustOK(createPurposeToken(context.Background(), p.(*PasswordResetPlugin).store, purposeReset, h.user.ID, time.Hour))(t)
	return serveJSON(h.r, http.MethodPost, "/auth/reset-password", map[string]string{"token": tok, "password": password})
}

func (h *changeHarness) waitMail(t *testing.T) sentMail {
	t.Helper()
	select {
	case m := <-h.sentCh:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mail")
		return sentMail{}
	}
}

func (h *changeHarness) passwordIs(pw string) bool {
	return CheckPassword(pw, h.store.users["a@example.com"].hash)
}

func fieldError(t *testing.T, w *httptest.ResponseRecorder, field string) string {
	t.Helper()
	env := decodeJSON[struct {
		Fields map[string][]string `json:"fields"`
	}](t, w)
	return strings.Join(env.Fields[field], ", ")
}

type fixedTwoFAChecker struct {
	enabled bool
	err     error
}

func (f *fixedTwoFAChecker) Name() string                          { return "fixed-2fa" }
func (f *fixedTwoFAChecker) Init(*AuthManager) error               { return nil }
func (f *fixedTwoFAChecker) RegisterRoutes(*router.Router, string) {}
func (f *fixedTwoFAChecker) HasTwoFactorEnabled(context.Context, string) (bool, error) {
	return f.enabled, f.err
}

func TestPasswordChangeNeedsSession(t *testing.T) {
	h := newChangeHarness(t, nil)
	wantCode(t, h.changePW("", "oldpw123", "brandnewpw1"), http.StatusUnauthorized)
	if !h.passwordIs("oldpw123") {
		t.Fatal("SECURITY: password changed without session")
	}
}

func TestPasswordChangeWrongCurrentRefused(t *testing.T) {
	h := newChangeHarness(t, nil)
	w := h.changePW(h.sess.Token, "guess-123", "brandnewpw1")
	if w.Code != http.StatusUnprocessableEntity || fieldError(t, w, "current_password") == "" || !h.passwordIs("oldpw123") {
		t.Fatalf("wrong current password: %d %s", w.Code, w.Body.String())
	}
	_ = mustOK(h.mgr.SessionStore().Get(context.Background(), h.sess.Token))(t)
}

func TestPasswordChangeWeakRefused(t *testing.T) {
	h := newChangeHarness(t, nil)
	for _, pw := range []string{"short", "oldpw123"} {
		if w := h.changePW(h.sess.Token, "oldpw123", pw); w.Code != http.StatusUnprocessableEntity || fieldError(t, w, "password") == "" {
			t.Fatalf("new password %q: %d %s", pw, w.Code, w.Body.String())
		}
	}
	if !h.passwordIs("oldpw123") {
		t.Fatal("refused new password was stored")
	}
}

func TestPasswordChangeConfirmMustMatch(t *testing.T) {
	h := newChangeHarness(t, nil)
	w := h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1", "confirm_password": "brandnewpw2"})
	if w.Code != http.StatusUnprocessableEntity || fieldError(t, w, "confirm_password") == "" || !h.passwordIs("oldpw123") {
		t.Fatalf("mismatched confirmation: %d %s", w.Code, w.Body.String())
	}
	w = h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1", "confirm_password": "brandnewpw1"})
	if w.Code != http.StatusOK || !h.passwordIs("brandnewpw1") {
		t.Fatalf("matching confirmation: %d %s", w.Code, w.Body.String())
	}
}

func TestPasswordChangeCrossSiteRefused(t *testing.T) {
	h := newChangeHarness(t, nil)
	w := serveForm(h.r, "/auth/password", url.Values{"current_password": {"oldpw123"}, "password": {"brandnewpw1"}},
		withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(&http.Cookie{Name: "session_id", Value: h.sess.Token}))
	if (w.Code != http.StatusForbidden && w.Code != http.StatusSeeOther) || !h.passwordIs("oldpw123") {
		t.Fatalf("SECURITY: cross-site form post: %d %s", w.Code, w.Body.String())
	}
}

func TestPasswordChangePendingTwoFARefused(t *testing.T) {
	h := newChangeHarness(t, nil)
	mustNoErr(t, h.mgr.SessionStore().(SessionPendingMarker).MarkPendingTwoFactor(context.Background(), h.sess.Token))
	wantCode(t, h.changePW(h.sess.Token, "oldpw123", "brandnewpw1"), http.StatusForbidden)
	if !h.passwordIs("oldpw123") {
		t.Fatal("SECURITY: pending 2FA session changed password")
	}
}

func TestPasswordChangeRevokesOthers(t *testing.T) {
	h := newChangeHarness(t, nil)
	ctx := context.Background()
	other, _ := h.mgr.SessionStore().Create(ctx, h.user.ID, time.Hour)
	serveJSON(h.r, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "a@example.com"})
	link := extractTokenFromBody(h.waitMail(t).Body)
	if link == "" {
		t.Fatal("no reset link issued")
	}
	w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1")
	wantCode(t, w, http.StatusOK)
	wantNoStore(t, w)
	if w.Body.String() != "{\"updated\":true}\n" || !h.passwordIs("brandnewpw1") || h.passwordIs("oldpw123") {
		t.Fatalf("unexpected change result: %q", w.Body.String())
	}
	if _, err := h.mgr.SessionStore().Get(ctx, other.Token); err == nil {
		t.Error("SECURITY: another session survived password change")
	}
	if s, err := h.mgr.SessionStore().Get(ctx, mustCookie(t, w, "session_id").Value); err != nil || s.UserID != h.user.ID || s.PendingTwoFactor {
		t.Fatalf("fresh session invalid: %v %+v", err, s)
	}
	if rw := serveJSON(h.r, http.MethodPost, "/auth/reset-password", map[string]string{"token": link, "password": "attackerpw1"}); rw.Code == http.StatusOK || !h.passwordIs("brandnewpw1") {
		t.Fatalf("SECURITY: pre-change reset link still set password: %d", rw.Code)
	}
}

func TestPasswordChangeKeepsTwoFAProof(t *testing.T) {
	h := newChangeHarness(t, nil)
	ctx := context.Background()
	h.mgr.Use(&fixedTwoFAChecker{enabled: true})
	mustNoErr(t, h.mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, h.sess.Token))
	w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1")
	wantCode(t, w, http.StatusOK)
	if s, err := h.mgr.SessionStore().Get(ctx, mustCookie(t, w, "session_id").Value); err != nil || s.PendingTwoFactor || !s.TwoFactorVerified {
		t.Fatalf("fresh session lost 2FA proof: %v %+v", err, s)
	}
}

func TestPasswordChangeNeedsTwoFAProof(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.Use(&fixedTwoFAChecker{enabled: true})
	if w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1"); w.Code != http.StatusForbidden || !h.passwordIs("oldpw123") {
		t.Fatalf("SECURITY: unproven session changed 2FA password: %d", w.Code)
	}
}

func TestPasswordChangeRateLimited(t *testing.T) {
	h := newChangeHarness(t, func(c *AuthConfig) {
		c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
	})
	var last int
	for range 5 {
		last = h.changePW(h.sess.Token, "guess-123", "brandnewpw1").Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("last guess answered %d, want 429", last)
	}
}

func TestPasswordChangeRefusesTokenAndEmbedCallers(t *testing.T) {
	h := newChangeHarness(t, nil)
	body := map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}
	wantCode(t, h.changeWith(context.WithValue(context.Background(), tokenScopesKey{}, []string{"*:*"}), body), http.StatusUnauthorized)
	wantCode(t, h.changeWith(grantCtx(t), body), http.StatusUnauthorized)
	if !h.passwordIs("oldpw123") {
		t.Fatal("token or embed caller changed password")
	}
}

func TestPasswordChangeRefusesOverlongPassword(t *testing.T) {
	h := newChangeHarness(t, nil)
	if w := h.changePW(h.sess.Token, "oldpw123", strings.Repeat("a", 129)); w.Code != http.StatusUnprocessableEntity || fieldError(t, w, "password") == "" {
		t.Fatalf("129-byte password: %d %s", w.Code, w.Body.String())
	}
}

func TestPasswordChangeTwoFALookupErrorRefuses(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.Use(&fixedTwoFAChecker{err: errors.New("2fa store down")})
	if w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1"); w.Code != http.StatusInternalServerError || !h.passwordIs("oldpw123") {
		t.Fatalf("failed 2FA lookup let change through: %d", w.Code)
	}
}

func TestPasswordResetMailsANotice(t *testing.T) {
	h := newChangeHarness(t, nil)
	wantCode(t, h.reset(t, "brandnewpw1"), http.StatusOK)
	if m := h.waitMail(t); m.To != "a@example.com" || !strings.Contains(m.Body, resetNoticeDone.English()) {
		t.Fatalf("unexpected reset notice: %+v", m)
	}
}

func TestPasswordResetRefusesOverlongPasswordKeepingToken(t *testing.T) {
	h := newChangeHarness(t, nil)
	if w := h.reset(t, strings.Repeat("a", 129)); w.Code != http.StatusBadRequest || !h.passwordIs("oldpw123") {
		t.Fatalf("129-byte reset password: %d", w.Code)
	}
}

func TestPasswordResetDefaultTTLIsOneHour(t *testing.T) {
	if got := NewPasswordResetPlugin(PasswordResetConfig{}).cfg.TokenTTL; got != time.Hour {
		t.Errorf("default reset TTL = %v, want 1h", got)
	}
}

func assertCrossSiteFormRefused(t *testing.T, path string, vals url.Values) {
	t.Helper()
	wantCode(t, serveForm(newChangeHarness(t, nil).r, path, vals, withReqHeader("Sec-Fetch-Site", "cross-site")), http.StatusForbidden)
}

func TestForgotPasswordCrossSiteRefused(t *testing.T) {
	assertCrossSiteFormRefused(t, "/auth/forgot-password", url.Values{"email": {"a@example.com"}})
}

func TestResetPasswordCrossSiteRefused(t *testing.T) {
	assertCrossSiteFormRefused(t, "/auth/reset-password", url.Values{"token": {"t"}, "password": {"a-new-long-password-1"}})
}

func TestPasswordChangeDropsOutstandingResetLinks(t *testing.T) {
	h := newChangeHarness(t, nil)
	p, _ := h.mgr.Plugin("password-reset")
	reset := p.(*PasswordResetPlugin)
	tok := mustOK(createPurposeToken(context.Background(), reset.store, purposeReset, h.user.ID, time.Hour))(t)
	wantCode(t, h.changePW(h.sess.Token, "oldpw123", "brandnewpw1"), http.StatusOK)
	if _, err := redeemPurposeToken(context.Background(), reset.store, purposeReset, tok); err == nil {
		t.Error("pre-change reset link still redeems after change")
	}
}

// ─── password change & remint races ─────────────────────────────────────────

type setOnlyRaceStore struct {
	*memoryUserStore
	afterRead func()
}

func (s *setOnlyRaceStore) SetPassword(_ context.Context, userID, hashed string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	e.hash, e.passwordSet = hashed, true
	return nil
}

func (s *setOnlyRaceStore) FindByEmail(ctx context.Context, email string) (User, string, error) {
	u, h, err := s.memoryUserStore.FindByEmail(ctx, email)
	if hook := s.afterRead; hook != nil {
		s.afterRead = nil
		hook()
	}
	return u, h, err
}

type entityRaceStore struct {
	*EntityUserStore
	afterRead func()
}

func (s *entityRaceStore) FindByEmail(ctx context.Context, email string) (User, string, error) {
	u, h, err := s.EntityUserStore.FindByEmail(ctx, email)
	if hook := s.afterRead; hook != nil {
		s.afterRead = nil
		hook()
	}
	return u, h, err
}

func raceChange(t *testing.T, store UserStore, userID string, arm func(reset func())) *httptest.ResponseRecorder {
	t.Helper()
	rig := newAuthRig(t, rigCore(), rigUserStore(store), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}))
	sess, _ := rig.mintSession(userID)
	resetHash, _ := HashPassword("resetpw123")
	arm(func() {
		if err := store.(PasswordSetter).SetPassword(context.Background(), userID, resetHash); err != nil {
			t.Errorf("reset write: %v", err)
		}
	})
	return rig.postJSON("/auth/password", map[string]string{"current_password": "oldpw123", "password": "attackerpw1"},
		withCookie(&http.Cookie{Name: "session_id", Value: sess.Token}))
}

func TestPasswordChangeLosesToReset(t *testing.T) {
	t.Run("entity store", func(t *testing.T) {
		users := NewEntityUserStore(sqltest.OpenMemory(t), "users")
		mustNoErr(t, users.EnsureSchema(context.Background()))
		u := seedUser(t, users, "a@example.com", "oldpw123")
		racer := &entityRaceStore{EntityUserStore: users}
		wantCode(t, raceChange(t, racer, u.GetID(), func(reset func()) { racer.afterRead = reset }), http.StatusUnprocessableEntity)
		_, stored, err := users.FindByEmail(context.Background(), "a@example.com")
		if err != nil || !CheckPassword("resetpw123", stored) {
			t.Fatalf("SECURITY: stale change overwrote completed reset (err=%v)", err)
		}
	})
	t.Run("store without a swap", func(t *testing.T) {
		racer := &setOnlyRaceStore{memoryUserStore: newMemoryUserStore()}
		u := seedUser(t, racer, "a@example.com", "oldpw123")
		wantCode(t, raceChange(t, racer, u.GetID(), func(reset func()) { racer.afterRead = reset }), http.StatusUnprocessableEntity)
		if !CheckPassword("resetpw123", racer.users["a@example.com"].hash) {
			t.Error("SECURITY: stale change overwrote completed reset")
		}
	})
}

func TestSwapPasswordPostgres(t *testing.T) {
	ctx := context.Background()
	users := NewEntityUserStore(openPGForBattery(t), "users")
	mustNoErr(t, users.EnsureSchema(ctx))
	u := mustOK(users.CreateUser(ctx, "swap@example.com", "h0", []string{"user"}))(t)
	if ok, err := users.SwapPassword(ctx, u.GetID(), "stale", "h2"); err != nil || ok {
		t.Errorf("SECURITY: swap from stale hash = %v, %v", ok, err)
	}
	if ok, err := users.SwapPassword(ctx, u.GetID(), "h0", "h1"); err != nil || !ok {
		t.Errorf("swap from stored hash = %v, %v", ok, err)
	}
	if _, stored, _ := users.FindByEmail(ctx, "swap@example.com"); stored != "h1" {
		t.Errorf("stored hash = %q, want h1", stored)
	}
}

func TestChangeRemintOvertakenByReset(t *testing.T) {
	h := newChangeHarness(t, nil)
	mem := h.mgr.SessionStore().(*MemorySessionStore)
	hooked, fired := &hookSessionStore{MemorySessionStore: mem}, false
	hooked.onCreate = func(ctx context.Context, uid string, ttl time.Duration) (*Session, error) {
		hooked.onCreate, fired = nil, true
		serveJSON(h.r, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "a@example.com"})
		tok := extractTokenFromBody(h.waitMail(t).Body)
		wantCode(t, serveJSON(h.r, http.MethodPost, "/auth/reset-password", map[string]string{"token": tok, "password": "ownerpw-new1"}), http.StatusOK)
		return mem.Create(ctx, uid, ttl)
	}
	h.mgr.sessionStore = hooked
	w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1")
	if !fired || !h.passwordIs("ownerpw-new1") {
		t.Fatalf("race setup incomplete: fired=%v", fired)
	}
	if c := findCookie(w, "session_id"); c != nil && c.Value != "" {
		if _, err := mem.Get(context.Background(), c.Value); err == nil {
			t.Error("SECURITY: change re-issued a live session after reset")
		}
	}
	mem.mu.RLock()
	defer mem.mu.RUnlock()
	for _, s := range mem.sessions {
		if s.UserID == h.user.ID {
			t.Errorf("SECURITY: session of %s outlived reset", h.user.ID)
		}
	}
}

// ─── login/reset race & shared hookedUsers / liveSessions ───────────────────

type hookedUsers struct {
	*EntityUserStore
	mu    sync.Mutex
	calls int
	at    int
	hook  func()
}

func (h *hookedUsers) FindByEmail(ctx context.Context, email string) (User, string, error) {
	u, hash, err := h.EntityUserStore.FindByEmail(ctx, email)
	h.mu.Lock()
	h.calls++
	var run func()
	if h.hook != nil && h.calls == h.at {
		run, h.hook = h.hook, nil
	}
	h.mu.Unlock()
	if run != nil {
		run()
	}
	return u, hash, err
}

func (h *hookedUsers) arm(at int, hook func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls, h.at, h.hook = 0, at, hook
}

func (h *hookedUsers) mustHaveFired(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hook != nil {
		t.Fatalf("hook armed for lookup %d never ran (%d lookups)", h.at, h.calls)
	}
}

func liveSessions(t *testing.T, c *claimRig, email string) int {
	t.Helper()
	u, _, err := c.store.FindByEmail(context.Background(), email)
	mustNoErr(t, err)
	purger, ok := c.mgr.SessionStore().(SessionUserPurger)
	if !ok {
		t.Fatal("rig session store cannot purge by user")
	}
	return mustOK(purger.DeleteByUser(context.Background(), u.GetID()))(t)
}

func setupLoginResetRace(t *testing.T, email, oldPW, newPW string) (*claimRig, *hookedUsers, func()) {
	t.Helper()
	var hooked *hookedUsers
	c := newClaimRig(t, func(s *EntityUserStore) UserStore {
		hooked = &hookedUsers{EntityUserStore: s}
		return hooked
	})
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": oldPW}, ""), http.StatusAccepted)
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": email}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	resetTok := extractTokenFromBody(body)
	return c, hooked, func() {
		if w := c.json("/auth/reset-password", map[string]string{"token": resetTok, "password": newPW}, ""); w.Code != http.StatusOK {
			t.Errorf("reset-password: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestLoginLosesRaceToReset(t *testing.T) {
	const email, oldPW, newPW = "racer@example.com", "old-password-1", "new-password-1"
	t.Run("reset between the hash read and the session", func(t *testing.T) {
		c, hooked, reset := setupLoginResetRace(t, email, oldPW, newPW)
		hooked.arm(1, reset)
		w := c.json("/auth/login", map[string]string{"email": email, "password": oldPW}, "")
		hooked.mustHaveFired(t)
		wantCode(t, w, http.StatusUnauthorized)
		if ck := sessionCookie(w); ck != "" {
			if _, err := c.mgr.SessionStore().Get(context.Background(), ck); err == nil {
				t.Fatal("session minted under old password is live after reset")
			}
		}
		if got := liveSessions(t, c, email); got != 0 {
			t.Fatalf("%d live sessions after reset, want 0", got)
		}
	})
	t.Run("reset after the re-check", func(t *testing.T) {
		c, hooked, reset := setupLoginResetRace(t, email, oldPW, newPW)
		hooked.arm(2, reset)
		w := c.json("/auth/login", map[string]string{"email": email, "password": oldPW}, "")
		hooked.mustHaveFired(t)
		wantCode(t, w, http.StatusOK)
		if _, err := c.mgr.SessionStore().Get(context.Background(), sessionCookie(w)); err == nil {
			t.Fatal("session survived reset purge")
		}
		resp := decodeJSON[struct {
			Token string `json:"token"`
		}](t, w)
		if resp.Token == "" || c.jwtStatus(resp.Token) != http.StatusUnauthorized {
			t.Fatalf("raced login JWT still accepted: %s", w.Body.String())
		}
	})
	t.Run("no reset", func(t *testing.T) {
		c, _, _ := setupLoginResetRace(t, email, oldPW, newPW)
		if c.login(email, oldPW) == "" {
			t.Fatal("plain login refused")
		}
	})
}

// ─── in-flight credential mints (API tokens & passkeys) across reset ────────

type hookAPITokenStore struct {
	*SQLAPITokenStore
	beforeCreate, afterCreate func()
}

func (s *hookAPITokenStore) Create(ctx context.Context, t APIToken, hash string) error {
	if h := s.beforeCreate; h != nil {
		s.beforeCreate = nil
		h()
	}
	err := s.SQLAPITokenStore.Create(ctx, t, hash)
	if h := s.afterCreate; h != nil && err == nil {
		s.afterCreate = nil
		h()
	}
	return err
}

func newInflightTokenRig(t *testing.T) (*authRig, *hookPasswordUserStore, *hookAPITokenStore, *TokensPlugin, *BasicUser) {
	t.Helper()
	_, sqlTokens, _ := newTokenTestDB(t)
	users := newHookPasswordUserStore()
	hash, _ := HashPassword("oldpw123")
	alice := &BasicUser{ID: "alice", Email: "alice@example.com"}
	entry := &storeEntry{user: alice, hash: hash, passwordSet: true}
	users.users[alice.Email], users.byID[alice.ID] = entry, entry
	tokens := &hookAPITokenStore{SQLAPITokenStore: sqlTokens}
	plugin := NewTokensPlugin(tokens)
	return newAuthRig(t, rigUserStore(users), rigPlugins(plugin)), users, tokens, plugin, alice
}

func sessionRecheckCtx(t *testing.T, rig *authRig, alice *BasicUser) (*Session, context.Context) {
	t.Helper()
	sess, _, err := rig.mgr.MintSession(context.Background(), alice.ID, time.Hour)
	mustNoErr(t, err)
	return sess, handler.WithPrincipalCheck(handler.SetUser(context.Background(), alice),
		sessionRecheck(rig.mgr, []string{sess.Token}, sessionAssurance{userID: alice.ID}, slog.Default()))
}

func assertAllTokensRevoked(t *testing.T, sqlTokens *SQLAPITokenStore, uid, msg string) {
	t.Helper()
	for _, tok := range mustOK(sqlTokens.List(context.Background(), OwnerKindUser, uid))(t) {
		if tok.RevokedAt == nil {
			t.Errorf("SECURITY: %s (token %s is live)", msg, tok.Prefix)
		}
	}
}

func TestTokenCreateOvertakenByReset(t *testing.T) {
	_, users, tokens, plugin, alice := newInflightTokenRig(t)
	tokens.beforeCreate = func() {
		resetHash, _ := HashPassword("resetpw123")
		mustNoErr(t, users.SetPassword(context.Background(), alice.ID, resetHash))
	}
	rec := serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, alice) }))
	if rec.Code == http.StatusOK {
		t.Errorf("SECURITY: token minted across reset was handed out: %s", rec.Body.String())
	}
	assertAllTokensRevoked(t, tokens.SQLAPITokenStore, alice.ID, "token minted across reset is live")
}

func TestTokenCreateAfterResetBeforeSnapshot(t *testing.T) {
	rig, users, tokens, plugin, alice := newInflightTokenRig(t)
	sess, ctx := sessionRecheckCtx(t, rig, alice)
	resetHash, _ := HashPassword("resetpw123")
	mustNoErr(t, users.SetPassword(context.Background(), alice.ID, resetHash))
	mustNoErr(t, rig.sessions.Delete(context.Background(), sess.Token))
	rec := serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCtx(func(context.Context) context.Context { return ctx }))
	if rec.Code == http.StatusOK {
		t.Errorf("SECURITY: token minted on deleted session was handed out: %s", rec.Body.String())
	}
	assertAllTokensRevoked(t, tokens.SQLAPITokenStore, alice.ID, "token minted on deleted session is live")
}

func TestTokenCreateOnLiveSession(t *testing.T) {
	rig, _, _, plugin, alice := newInflightTokenRig(t)
	_, ctx := sessionRecheckCtx(t, rig, alice)
	wantCode(t, serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCtx(func(context.Context) context.Context { return ctx })), http.StatusOK)
}

func TestTokenUndoSurvivesClientHangup(t *testing.T) {
	_, users, tokens, plugin, alice := newInflightTokenRig(t)
	ctx, hangUp := context.WithCancel(handler.SetUser(context.Background(), alice))
	defer hangUp()
	tokens.afterCreate = func() {
		resetHash, _ := HashPassword("resetpw123")
		mustNoErr(t, users.SetPassword(context.Background(), alice.ID, resetHash))
		hangUp()
	}
	serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCtx(func(context.Context) context.Context { return ctx }))
	assertAllTokensRevoked(t, tokens.SQLAPITokenStore, alice.ID, "client hangup kept token minted across reset live")
}

type ctxStrictPasskeys struct {
	PasskeyStore
	beforeAdd, afterAdd func()
}

func (s *ctxStrictPasskeys) AddPasskey(ctx context.Context, c PasskeyCredential, maxPerUser int) error {
	if h := s.beforeAdd; h != nil {
		s.beforeAdd = nil
		h()
	}
	err := s.PasskeyStore.AddPasskey(ctx, c, maxPerUser)
	if h := s.afterAdd; h != nil && err == nil {
		s.afterAdd = nil
		h()
	}
	return err
}

func (s *ctxStrictPasskeys) DeletePasskey(ctx context.Context, userID string, id []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.PasskeyStore.DeletePasskey(ctx, userID, id)
}

func TestPasskeyUndoSurvivesClientHangup(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := f.session(t, "u-alice")
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", cookie, nil))
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	strict := &ctxStrictPasskeys{PasskeyStore: f.pk.store, beforeAdd: func() { f.resetAlice(t) }, afterAdd: hangUp}
	f.pk.store = strict
	serveJSON(f.r, http.MethodPost, "https://example.com/auth/passkey/register", registerBody(a, ch),
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(&http.Cookie{Name: "session_id", Value: cookie}),
		withCtx(func(context.Context) context.Context { return ctx }))
	if keys := mustOK(strict.ListPasskeys(context.Background(), "u-alice"))(t); len(keys) != 0 {
		t.Fatalf("SECURITY: client hangup kept %d passkey(s) across reset", len(keys))
	}
}

func TestPasskeyRegisterOvertakenByReset(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := f.session(t, "u-alice")
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", cookie, nil))
	hooked := &ctxStrictPasskeys{PasskeyStore: f.pk.store, beforeAdd: func() { f.resetAlice(t) }}
	f.pk.store = hooked
	if w := f.do(t, "POST", "/passkey/register", cookie, registerBody(a, ch)); w.Code == http.StatusCreated {
		t.Errorf("SECURITY: passkey registered across reset answered 201")
	}
	if keys := mustOK(hooked.ListPasskeys(context.Background(), "u-alice"))(t); len(keys) != 0 {
		t.Fatalf("SECURITY: %d passkey(s) registered across reset survived", len(keys))
	}
}
