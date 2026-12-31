package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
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
	t.Cleanup(func() { dummyHashes.Delete(hasherKey(countingHasher{})) })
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
	for name, verified := range map[string]bool{"session without a second step": false, "session past its second step": true} {
		t.Run(name, func(t *testing.T) {
			h := newChangeHarness(t, nil)
			if verified {
				okErr(t, h.mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(context.Background(), h.sess.Token))
			}
			h.mgr.Use(&fixedTwoFAChecker{err: errors.New("2fa store down")})
			if w := h.changePW(h.sess.Token, "oldpw123", "brandnewpw1"); w.Code != http.StatusInternalServerError || !h.passwordIs("oldpw123") {
				t.Fatalf("failed 2FA lookup let change through: %d", w.Code)
			}
		})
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
	rig, users, tokens, plugin, alice := newInflightTokenRig(t)
	tokens.beforeCreate = func() {
		resetHash, _ := HashPassword("resetpw123")
		mustNoErr(t, users.SetPassword(context.Background(), alice.ID, resetHash))
	}
	req := withTestSession(t, rig.mgr, bearerRequestWithJSON(http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`), alice)
	rec := httptest.NewRecorder()
	plugin.createTokenHandler().ServeHTTP(rec, req)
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
		withCookie(&http.Cookie{Name: rig.mgr.Config().SessionCookie, Value: sess.Token}),
		withCtx(func(context.Context) context.Context { return ctx }))
	if rec.Code == http.StatusOK {
		t.Errorf("SECURITY: token minted on deleted session was handed out: %s", rec.Body.String())
	}
	assertAllTokensRevoked(t, tokens.SQLAPITokenStore, alice.ID, "token minted on deleted session is live")
}

func TestTokenCreateOnLiveSession(t *testing.T) {
	rig, _, _, plugin, alice := newInflightTokenRig(t)
	sess, ctx := sessionRecheckCtx(t, rig, alice)
	wantCode(t, serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCookie(&http.Cookie{Name: rig.mgr.Config().SessionCookie, Value: sess.Token}),
		withCtx(func(context.Context) context.Context { return ctx })), http.StatusOK)
}

func TestTokenUndoSurvivesClientHangup(t *testing.T) {
	rig, users, tokens, plugin, alice := newInflightTokenRig(t)
	sess, err := rig.mgr.SessionStore().Create(context.Background(), alice.ID, time.Hour)
	mustNoErr(t, err)
	ctx, hangUp := context.WithCancel(handler.SetUser(context.Background(), alice))
	defer hangUp()
	tokens.afterCreate = func() {
		resetHash, _ := HashPassword("resetpw123")
		mustNoErr(t, users.SetPassword(context.Background(), alice.ID, resetHash))
		hangUp()
	}
	serveJSON(http.HandlerFunc(plugin.createTokenHandler()), http.MethodPost, "/auth/tokens", `{"name":"keep","scopes":["a:b"]}`,
		withCookie(&http.Cookie{Name: rig.mgr.Config().SessionCookie, Value: sess.Token}),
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

const (
	deadToken = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef" // not-a-secret: an unverifiable fixture token
	jsonType  = "application/json"
	textType  = "text/plain"
	formType  = "application/x-www-form-urlencoded"
)

func newRLAuthManager(t *testing.T, rlCfg RateLimiterConfig) *AuthManager {
	t.Helper()
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie, c.LoginRateLimit = time.Hour, "session_id", &rlCfg
		}),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Minute, RateLimit: &rlCfg, TwoFactorURL: "/login/2fa"}),
			NewTwoFAPlugin(TwoFAConfig{RateLimit: &rlCfg}),
		),
	)
	return rig.mgr
}

func hammer(t *testing.T, r *router.Router, method, path string, payload any, ip string, want429AfterN int, opts ...reqOption) {
	t.Helper()
	base := append([]reqOption{withRemoteAddr(ip + ":12345")}, opts...)
	for i := range want429AfterN + 5 {
		w := serveJSON(r, method, path, payload, base...)
		if i < want429AfterN {
			if w.Code == http.StatusTooManyRequests {
				t.Fatalf("attempt %d: rate limit fired too early (want first %d to pass)", i+1, want429AfterN)
			}
			continue
		}
		wantCode(t, w, http.StatusTooManyRequests)
		if w.Header().Get("Retry-After") == "" {
			t.Errorf("attempt %d: expected Retry-After header on 429", i+1)
		}
		return
	}
	t.Fatal("never saw 429")
}

func expectThrottled(t *testing.T, n int, do func() *httptest.ResponseRecorder, okCodes ...int) *httptest.ResponseRecorder {
	t.Helper()
	var first429 *httptest.ResponseRecorder
	for range n {
		w := do()
		switch {
		case w.Code == http.StatusTooManyRequests:
			if first429 == nil {
				first429 = w
			}
		case slices.Contains(okCodes, w.Code):
		default:
			t.Fatalf("unexpected status %d (body=%s)", w.Code, w.Body.String())
		}
	}
	if first429 == nil {
		t.Fatalf("%d rapid requests were never throttled (0 of %d were 429)", n, n)
	}
	return first429
}

// ─── HTTP rate limit tests ──────────────────────────────────────────────────

func TestRateLimit_Login(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}))
	hammer(t, r, http.MethodPost, "/auth/login", map[string]string{"email": "x@y.com", "password": "wrong"}, "1.2.3.4", 3)
}

func TestRateLimit_MagicLinkSend(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}))
	hammer(t, r, http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "x@y.com"}, "5.6.7.8", 2)
}

func TestRateLimit_TwoFAChallenge(t *testing.T) {
	mgr := newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	user, err := mgr.UserStore().CreateUser(t.Context(), "ux@example.com", "hash", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.SessionStore().Create(t.Context(), user.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hammer(t, mountRoutes(mgr), http.MethodPost, "/auth/2fa/challenge", `{"code":"000000"}`, "9.9.9.9", 2,
		withCookie(&http.Cookie{Name: "session_id", Value: sess.Token}))
}

func TestRateLimit_IgnoresUnconfiguredXFF(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}))
	body := map[string]string{"email": "x@y.com", "password": "wrong"}
	for i := range 5 {
		w := serveJSON(r, http.MethodPost, "/auth/login", body,
			withReqHeader("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i)), withRemoteAddr("5.6.7.8:9999"))
		if i >= 2 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d: expected 429 with untrusted XFF, got %d", i+1, w.Code)
		}
	}
}

func TestRateLimit_PerAccount_BlocksIPRotationAttack(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
		}))
	body := map[string]string{"email": "victim@example.com", "password": "wrong"}
	for i := range 6 {
		w := rig.postJSON("/auth/login", body, withRemoteAddr(fmt.Sprintf("10.0.0.%d:9999", i+1)))
		if i >= 3 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d from rotating IP must 429; got %d", i+1, w.Code)
		}
	}
}

func TestRateLimit_PerAccount_DifferentEmailsNotBlocked(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}
		}))
	for range 3 {
		rig.postJSON("/auth/login", map[string]string{"email": "victim@example.com", "password": "wrong"}, withRemoteAddr("1.2.3.4:9999"))
	}
	if w := rig.postJSON("/auth/login", map[string]string{"email": "other@example.com", "password": "wrong"}, withRemoteAddr("1.2.3.4:9999")); w.Code == http.StatusTooManyRequests {
		t.Fatal("other@example.com got 429 after victim@ was burned")
	}
}

func TestRateLimit_TrustForwardedFor_OptIn(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute, TrustForwardedFor: true}))
	body := map[string]string{"email": "x@y.com", "password": "wrong"}
	for i := range 5 {
		w := serveJSON(r, http.MethodPost, "/auth/login", body,
			withReqHeader("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i)), withRemoteAddr("5.6.7.8:9999"))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d: with TrustForwardedFor and rotating XFF, must NOT 429", i+1)
		}
	}
}

func TestRateLimit_DevModeRelaxesPerIPLogin(t *testing.T) {
	rig := newAuthRig(t, rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.DevMode = true
			c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 1_000_000, Window: time.Minute}
		}))
	for i := range 10 {
		w := rig.postJSON("/auth/login", map[string]string{"email": fmt.Sprintf("tool-%d@example.com", i), "password": "wrong"}, withRemoteAddr("127.0.0.1:1234"))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d: DevMode per-IP login limiter throttled local tooling", i+1)
		}
	}
}

func TestAuthLimitRoundsUpRetryAfter(t *testing.T) {
	rl := NewRateLimiter(RateLimiterConfig{MaxAttempts: 1, BlockDuration: 1250 * time.Millisecond})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if !rl.guard(httptest.NewRecorder(), req) {
		t.Fatal("first request blocked")
	}
	w := httptest.NewRecorder()
	if rl.guard(w, req) || w.Code != http.StatusTooManyRequests || w.Result().Header.Get("Retry-After") != "2" {
		t.Errorf("expected 429 with Retry-After 2, got %d %v", w.Code, w.Header())
	}
}

func TestRetryAfterNeverZeroWhileLimited(t *testing.T) {
	rl := newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 1, Window: time.Second, BlockDuration: 400 * time.Millisecond}, "retry_after_test")
	if !rl.guard(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/login", nil)) {
		t.Fatal("first attempt was not allowed")
	}
	blocked := httptest.NewRecorder()
	if rl.guard(blocked, httptest.NewRequest(http.MethodPost, "/login", nil)) {
		t.Fatal("second attempt was allowed inside the window")
	}
	wantCode(t, blocked, http.StatusTooManyRequests)
	if got := blocked.Header().Get("Retry-After"); got != "1" {
		t.Errorf("SECURITY: [retry-after-zero] Retry-After = %q, want \"1\"", got)
	}
}

// ─── default endpoint throttles & body limits ───────────────────────────────

func rigSessID() rigOption {
	return rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" })
}

func setupDefaultResetRig(t *testing.T) *authRig {
	t.Helper()
	rig := newAuthRig(t, rigProd(), rigUserStore(newHookPasswordUserStore()), rigCore(), rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", DevMode: true})))
	rig.seedUser("alice@example.com", "password123")
	return rig
}

func setupDefaultMagicRig(t *testing.T) *authRig {
	t.Helper()
	return newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", DevMode: true})))
}

func setupTwoFADefaultRig(t *testing.T, state TwoFAState) (*authRig, *http.Cookie, string) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigProd(), rigSessID(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa))
	u := rig.seedUser("alice@example.com", "password123")
	if state.Secret == "" {
		state.Secret = GenerateSecret()
	}
	if err := twofa.store.SetTwoFA(context.Background(), u.GetID(), &state); err != nil {
		t.Fatal(err)
	}
	return rig, rig.loginCookie("alice@example.com", "password123"), GenerateTOTP(state.Secret, 0)
}

func TestResetRequestDefaultThrottle(t *testing.T) {
	rig := setupDefaultResetRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/forgot-password", map[string]string{"email": "alice@example.com"})
	}, http.StatusOK)
}

func TestResetConfirmDefaultThrottle(t *testing.T) {
	rig := setupDefaultResetRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/reset-password", map[string]string{"token": deadToken, "password": "newpassword123"})
	}, http.StatusUnauthorized)
}

func TestMagicLinkSendDefaultThrottle(t *testing.T) {
	rig := setupDefaultMagicRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/magic-link/send", map[string]string{"email": "alice@example.com"})
	}, http.StatusOK)
}

func TestMagicLinkVerifyDefaultThrottle(t *testing.T) {
	rig := setupDefaultMagicRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.do(http.MethodPost, "/auth/magic-link/verify", strings.NewReader("token="+deadToken), withContentType("application/x-www-form-urlencoded")) // not-a-secret: the fixture token in a form body
	}, http.StatusUnauthorized)
}

func TestVerifyEmailSendDefaultThrottle(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", DevMode: true})))
	rig.seedUser("alice@example.com", "password123")
	ck := rig.loginCookie("alice@example.com", "password123")
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.do(http.MethodPost, "/auth/send-verification", nil, withCookie(ck))
	}, http.StatusOK)
}

func TestTwoFADefaultChallengeThrottle(t *testing.T) {
	rig, ck, wrongCode := setupTwoFADefaultRig(t, TwoFAState{Enabled: true, Verified: true})
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/2fa/challenge", map[string]string{"code": wrongCode}, withCookie(ck))
	}, http.StatusUnauthorized, http.StatusBadRequest)
}

func TestTwoFAVerifyDefaultThrottle(t *testing.T) {
	rig, ck, wrongCode := setupTwoFADefaultRig(t, TwoFAState{Enabled: false})
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/2fa/verify", map[string]string{"code": wrongCode}, withCookie(ck))
	}, http.StatusUnauthorized, http.StatusBadRequest)
}

func TestVerifyEmailRedeemDefaultThrottle(t *testing.T) {
	r, session := newProbeVerifyRig(t).routes(t)
	first429 := expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return probeDo(r, session, get("/auth/verify-email?token="+deadToken).withCookie())
	}, http.StatusUnauthorized)
	if first429.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
}

func postOversizedExpect413(t *testing.T, r http.Handler, path, field string, opts ...reqOption) {
	t.Helper()
	w := serveJSON(r, http.MethodPost, path, map[string]string{field: strings.Repeat("A", 5*1024*1024)}, opts...)
	wantCode(t, w, http.StatusRequestEntityTooLarge)
}

func TestHandlerBodyLimit_MagicLinkSend(t *testing.T) {
	rig := newAuthRig(t, rigCore(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: &recordingMailer{}})))
	postOversizedExpect413(t, rig.router, "/auth/magic-link/send", "email")
}

func TestHandlerBodyLimit_TwoFAEndpoints(t *testing.T) {
	for _, path := range []string{"/auth/2fa/verify", "/auth/2fa/challenge"} {
		t.Run(path, func(t *testing.T) {
			rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
			u := rig.seedUser("u1@example.com", "hash")
			_, ck := rig.mintSession(u.GetID())
			postOversizedExpect413(t, rig.router, path, "code", withCookie(ck))
		})
	}
}

func TestHandlerBodyLimit_Login(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	postOversizedExpect413(t, rig.router, "/auth/login", "email")
}

func TestHandlerBodyLimit_Register(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	postOversizedExpect413(t, rig.router, "/auth/register", "email")
}

// ─── limiter ordering (refused requests spare the budget) ───────────────────

type probeCall struct {
	method, path, body, ctype string
	withSession, crossSite    bool
}

func post(path, body, ctype string) probeCall {
	return probeCall{method: http.MethodPost, path: path, body: body, ctype: ctype}
}

func get(path string) probeCall              { return probeCall{method: http.MethodGet, path: path} }
func (c probeCall) withCookie() probeCall    { c.withSession = true; return c }
func (c probeCall) fromOtherSite() probeCall { c.crossSite = true; return c }
func form(fields url.Values) string          { return fields.Encode() }

func probeDo(r *router.Router, session string, c probeCall) *httptest.ResponseRecorder {
	var opts []reqOption
	if c.ctype != "" {
		opts = append(opts, withContentType(c.ctype))
	}
	if c.withSession && session != "" {
		opts = append(opts, withReqHeader("Cookie", "session_id="+session))
	}
	if c.crossSite {
		opts = append(opts, withOrigin("https://evil.example"), withHost("app.example"))
	} else {
		opts = append(opts, withReqHeader("Sec-Fetch-Site", "same-origin"))
	}
	return serveReq(r, c.method, c.path, strings.NewReader(c.body), opts...)
}

type probeVerifyRig struct {
	store  *userStoreWithPassword
	plugin *EmailVerificationPlugin
	mails  *stubEmailSender
	r      *router.Router
}

func newProbeVerifyRig(t *testing.T) *probeVerifyRig {
	t.Helper()
	g := &probeVerifyRig{store: newUserStoreWithPassword(), mails: &stubEmailSender{}}
	g.plugin = NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: g.mails})
	rig := newAuthRig(t, rigProd(), rigSessID(), rigUserStore(g.store), rigCore(), rigPlugins(g.plugin))
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	e := &storeEntry{user: &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}, hash: hash}
	g.store.users["alice@example.com"], g.store.byID["u-1"] = e, e
	g.r = rig.router
	return g
}

func (g *probeVerifyRig) routes(t *testing.T) (*router.Router, string) {
	t.Helper()
	rec := serveJSON(g.r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	wantCode(t, rec, http.StatusOK)
	return g.r, mustCookie(t, rec, "session_id").Value
}

func (g *probeVerifyRig) moveAddress(from, to string) {
	e := g.store.users[from]
	delete(g.store.users, from)
	e.user.(*BasicUser).Email = to
	g.store.users[to] = e
}

type probeShape struct {
	name    string
	refusal int
	call    probeCall
}

type budgetSurface struct {
	name        string
	limit, want int
	build       func(t *testing.T) (*router.Router, string)
	shapes      []probeShape
	legit       probeCall
}

func TestRefusedRequestsSpareTheBudget(t *testing.T) {
	for _, s := range budgetSurfaces() {
		for _, shape := range s.shapes {
			t.Run(s.name+" ["+shape.name+"]", func(t *testing.T) { assertSparesBudget(t, s, shape) })
		}
	}
}

func assertSparesBudget(t *testing.T, s budgetSurface, shape probeShape) {
	t.Helper()
	r, session := s.build(t)
	for i := range s.limit {
		if w := probeDo(r, session, shape.call); w.Code == http.StatusTooManyRequests {
			t.Fatalf("refused request %d was counted: 429", i+1)
		}
	}
	if w := probeDo(r, session, s.legit); w.Code != s.want {
		t.Fatalf("SECURITY: %d %q requests consumed budget: legit answered %d, want %d", s.limit, shape.name, w.Code, s.want)
	}
	r, session = s.build(t)
	wantCode(t, probeDo(r, session, shape.call), shape.refusal)
}

func budgetSurfaces() []budgetSurface {
	resetBody := `{"token":"` + deadToken + `","password":"newpassword123"}`
	codeBody, totpBody := `{"code":"12345678"}`, `{"code":"000000"}`
	pwBody := `{"current_password":"wrongpassword1","password":"newpassword123"}`
	probePw := func(t *testing.T) (*router.Router, string) {
		rig := newAuthRig(t, rigProd(), rigSessID(), rigUserStore(newHookPasswordUserStore()), rigCore())
		u := rig.seedUser("alice@example.com", "password123")
		_, ck := rig.mintSession(u.GetID())
		return rig.router, ck.Value
	}
	probeReset := func(t *testing.T) (*router.Router, string) { return setupDefaultResetRig(t).router, "" }
	probeMagic := func(t *testing.T) (*router.Router, string) { return setupDefaultMagicRig(t).router, "" }
	probeCode := func(t *testing.T) (*router.Router, string) {
		return newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewEmailCodePlugin(EmailCodeConfig{DevMode: true}))).router, ""
	}
	probeEnrol := func(t *testing.T) (*router.Router, string) {
		rig, ck, _ := setupTwoFADefaultRig(t, TwoFAState{Enabled: false})
		return rig.router, ck.Value
	}
	probeChallenge := func(t *testing.T) (*router.Router, string) {
		rig, ck, _ := setupTwoFADefaultRig(t, TwoFAState{Enabled: true, Verified: true})
		return rig.router, ck.Value
	}
	probeVerify := func(t *testing.T) (*router.Router, string) { return newProbeVerifyRig(t).routes(t) }
	return []budgetSurface{
		{"POST /auth/password", 30, http.StatusUnprocessableEntity, probePw, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/password", pwBody, textType).withCookie().fromOtherSite()},
			{"no session", http.StatusUnauthorized, post("/auth/password", pwBody, jsonType)},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/password", pwBody, textType).withCookie()},
		}, post("/auth/password", pwBody, jsonType).withCookie()},
		{"POST /auth/forgot-password", 10, http.StatusOK, probeReset, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/forgot-password", form(url.Values{"email": {"alice@example.com"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/forgot-password", `{"email":"alice@example.com"}`, textType)},
		}, post("/auth/forgot-password", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/reset-password", 10, http.StatusUnauthorized, probeReset, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/reset-password", form(url.Values{"token": {deadToken}, "password": {"newpassword123"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/reset-password", resetBody, textType)},
		}, post("/auth/reset-password", resetBody, jsonType)},
		{"POST /auth/magic-link/send", 10, http.StatusOK, probeMagic, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType)},
		}, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/magic-link/verify", 30, http.StatusUnauthorized, probeMagic, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), textType)},
		}, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), formType)}, // not-a-secret: the fixture token in a form body
		{"POST /auth/email-code/send", 10, http.StatusOK, probeCode, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/email-code/send", form(url.Values{"email": {"erin@example.com"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/send", `{"email":"erin@example.com"}`, textType)},
		}, post("/auth/email-code/send", `{"email":"erin@example.com"}`, jsonType)},
		{"POST /auth/email-code/verify", 30, http.StatusUnauthorized, probeCode, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/email-code/verify", form(url.Values{"code": {"12345678"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/verify", codeBody, textType)},
		}, post("/auth/email-code/verify", codeBody, jsonType)},
		{"POST /auth/send-verification", 10, http.StatusOK, probeVerify, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/send-verification", "", "").withCookie().fromOtherSite()},
			{"no session", http.StatusUnauthorized, post("/auth/send-verification", "", "")},
		}, post("/auth/send-verification", "", "").withCookie()},
		{"GET /auth/verify-email", 30, http.StatusUnauthorized, probeVerify, []probeShape{
			{"no session", http.StatusUnauthorized, get("/auth/verify-email?token=" + deadToken)},
		}, get("/auth/verify-email?token=" + deadToken).withCookie()},
		{"POST /auth/2fa/verify", 10, http.StatusUnauthorized, probeEnrol, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/2fa/verify", totpBody, textType).withCookie().fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/verify", totpBody, textType).withCookie()},
			{"no session", http.StatusUnauthorized, post("/auth/2fa/verify", totpBody, jsonType)},
		}, post("/auth/2fa/verify", totpBody, jsonType).withCookie()},
		{"POST /auth/2fa/challenge", 10, http.StatusUnauthorized, probeChallenge, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/2fa/challenge", form(url.Values{"code": {"000000"}}), formType).withCookie().fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/challenge", totpBody, textType).withCookie()},
			{"no session", http.StatusUnauthorized, post("/auth/2fa/challenge", totpBody, jsonType)},
		}, post("/auth/2fa/challenge", totpBody, jsonType).withCookie()},
	}
}

// ─── erasure & window parity ────────────────────────────────────────────────

func TestEraseRemovesLoginLimitRows(t *testing.T) {
	for _, scope := range []string{"", "acct_login"} {
		t.Run("scope="+scope, func(t *testing.T) { eraseLoginLimitRows(t, scope) })
	}
}

func initLoginLimitManager(t *testing.T, rig *eraseRig, cfg *RateLimiterConfig) {
	t.Helper()
	mgrCfg := rig.config()
	mgrCfg.LoginRateLimitPerAccount = cfg
	t.Cleanup(func() {
		datexport.UnregisterEraser("auth_login_limits")
		datexport.UnregisterEraser("auth_login_limit_attempts")
	})
	initAuthManager(t, mgrCfg, NewCorePlugin())
}

func eraseLoginLimitRows(t *testing.T, scope string) {
	t.Helper()
	ctx, rig := context.Background(), newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: NewSQLRateLimitStore(rig.db, "login_limits"), Scope: scope}
	initLoginLimitManager(t, rig, &cfg)

	const email, other = "erase-limit@example.com", "keep-limit@example.com"
	u := seedUser(t, rig.users, email, "password123")
	limiter := newScopedRateLimiter(cfg, "login_account")
	for _, e := range []string{email, email, other, other} {
		limiter.AllowContext(ctx, "account:"+e)
	}
	tables := []string{"login_limits", "login_limits_attempts"}
	rows := func(table, addr string) int {
		return countRows(t, rig.db, `"`+table+`" WHERE rl_key LIKE ?`, "%account:"+addr)
	}
	for _, tbl := range tables {
		if rows(tbl, email) == 0 || rows(tbl, other) == 0 {
			t.Fatalf("setup bug: %s holds no row for both accounts", tbl)
		}
	}
	rig.erase(t, u.GetID())
	for _, tbl := range tables {
		if n := rows(tbl, email); n != 0 {
			t.Errorf("%s still holds %d row(s) for erased email", tbl, n)
		}
		if rows(tbl, other) == 0 {
			t.Errorf("%s lost another account's rows", tbl)
		}
	}
}

func TestEraseRemovesFoldedLoginLimit(t *testing.T) {
	ctx, rig := context.Background(), newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: NewSQLRateLimitStore(rig.db, "login_limits")}
	initLoginLimitManager(t, rig, &cfg)

	email := strings.Repeat("a", 237) + "@example.com"
	u := seedUser(t, rig.users, email, "password123")
	limiter := newScopedRateLimiter(cfg, "login_account")
	for range 2 {
		limiter.AllowContext(ctx, "account:"+email)
	}
	key := ratelimit.StoreKey("login_account", "account:"+email)
	if !strings.Contains(key, "|sha256:") {
		t.Fatalf("setup bug: key stored as written (%q)", key)
	}
	tables := []string{"login_limits", "login_limits_attempts"}
	for _, tbl := range tables {
		if countRows(t, rig.db, `"`+tbl+`" WHERE rl_key = ?`, key) == 0 {
			t.Fatalf("setup bug: %s holds no row for folded key", tbl)
		}
	}
	rig.erase(t, u.GetID())
	for _, tbl := range tables {
		if n := countRows(t, rig.db, `"`+tbl+`" WHERE rl_key = ?`, key); n != 0 {
			t.Errorf("SECURITY: %s still holds %d row(s) for erased address", tbl, n)
		}
	}
}

func TestRateLimitWindowParity(t *testing.T) {
	const block = 400 * time.Millisecond
	cfg := ratelimit.Config{MaxAttempts: 3, Window: time.Minute, BlockDuration: block, Scope: "parity"}
	sqlStore := func(open func(*testing.T) *sql.DB) func(*testing.T) ratelimit.Store {
		return func(t *testing.T) ratelimit.Store {
			s := NewSQLRateLimitStore(open(t), "parity_rate_limits")
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	sites := map[string]func(*testing.T) ratelimit.Store{
		"memory":   func(*testing.T) ratelimit.Store { return nil },
		"sqlite":   sqlStore(func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }),
		"postgres": sqlStore(pgtest.DB),
	}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.Store = open(t)
			rl := ratelimit.NewLimiter(c)
			admitWindow(t, rl, "first window", block, "k")
			time.Sleep(block + 100*time.Millisecond)
			admitWindow(t, rl, "after the block", block, "k")
			if ok, _, err := rl.Admit(context.Background(), "other"); !ok || err != nil {
				t.Fatalf("another key was refused: %v", err)
			}
			for _, folded := range []string{strings.Repeat("long", 65), "own\x00er"} {
				admitWindow(t, rl, "folded key", block, folded)
				time.Sleep(block + 100*time.Millisecond)
				admitWindow(t, rl, "folded key after block", block, folded)
			}
		})
	}
}

func admitWindow(t *testing.T, rl *ratelimit.Limiter, phase string, block time.Duration, key string) {
	t.Helper()
	for i, w := range []bool{true, true, true, false, false} {
		ok, retry, err := rl.Admit(context.Background(), key)
		if err != nil || ok != w {
			t.Fatalf("%s attempt %d: allowed %v, %v; want %v", phase, i+1, ok, err, w)
		}
		if !ok && (retry <= 0 || retry > block) {
			t.Fatalf("%s attempt %d: retry %v, want within %v", phase, i+1, retry, block)
		}
	}
}

// ─── SQLRateLimitStore unit, atomicity & sweep tests ────────────────────────

func newRLStore(t *testing.T) (*SQLRateLimitStore, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, s.EnsureSchema(context.Background()))
	return s, db
}

func rlTestConfig() RateLimiterConfig {
	return RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour}
}

func wantRLAllow(t *testing.T, s *SQLRateLimitStore, key string, cfg RateLimiterConfig) {
	t.Helper()
	if ok, retry, err := s.Allow(context.Background(), key, cfg); err != nil || !ok {
		t.Fatalf("Allow(%q) = ok=%v retry=%v err=%v; want allowed", key, ok, retry, err)
	}
}

func wantRLBlock(t *testing.T, s *SQLRateLimitStore, key string, cfg RateLimiterConfig) time.Duration {
	t.Helper()
	ok, retry, err := s.Allow(context.Background(), key, cfg)
	if err != nil || ok {
		t.Fatalf("Allow(%q) = ok=%v retry=%v err=%v; want blocked", key, ok, retry, err)
	}
	return retry
}

func TestSQLRateLimit_BlocksAtMax(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := rlTestConfig()
	for range 3 {
		wantRLAllow(t, s, "ip:1.2.3.4", cfg)
	}
	if retry := wantRLBlock(t, s, "ip:1.2.3.4", cfg); retry != cfg.BlockDuration {
		t.Errorf("retryAfter = %v, want %v", retry, cfg.BlockDuration)
	}
	if retry := wantRLBlock(t, s, "ip:1.2.3.4", cfg); retry <= 0 {
		t.Fatalf("blocked follow-up retry = %v, want > 0", retry)
	}
}

func TestSQLRateLimit_KeysIndependent(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := rlTestConfig()
	for range 4 {
		_, _, _ = s.Allow(context.Background(), "ip:1.1.1.1", cfg)
	}
	wantRLAllow(t, s, "ip:2.2.2.2", cfg)
}

func TestSQLRateLimit_SharedAcrossLimiters(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour, Store: s, Scope: "login_ip"}
	replicaA, replicaB := NewRateLimiter(cfg), NewRateLimiter(cfg)
	for i, rl := range []*RateLimiter{replicaA, replicaB, replicaA} {
		if ok, _ := rl.Allow("9.9.9.9"); !ok {
			t.Fatalf("attempt %d should pass", i+1)
		}
	}
	if ok, _ := replicaB.Allow("9.9.9.9"); ok {
		t.Fatal("attempt 4 via B must block")
	}
	if ok, retry := replicaA.Allow("9.9.9.9"); ok || retry <= 0 {
		t.Fatalf("block must propagate to A: ok=%v retry=%v", ok, retry)
	}
}

func TestSQLRateLimit_ScopesIsolated(t *testing.T) {
	s, _ := newRLStore(t)
	base := RateLimiterConfig{MaxAttempts: 2, Window: time.Hour, BlockDuration: time.Hour, Store: s}
	login, twofa := newScopedRateLimiter(base, "login_ip"), newScopedRateLimiter(base, "twofa")
	login.Allow("1.2.3.4")
	login.Allow("1.2.3.4")
	if ok, _ := login.Allow("1.2.3.4"); ok {
		t.Fatal("login budget should be exhausted")
	}
	if ok, _ := twofa.Allow("1.2.3.4"); !ok {
		t.Fatal("2FA budget must be independent of login's")
	}
}

func TestSQLRateLimit_WindowExpiry(t *testing.T) {
	s, db := newRLStore(t)
	cfg := rlTestConfig()
	old := time.Now().Add(-2 * cfg.Window).UnixMilli()
	for range 3 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:5.5.5.5', $1)", old)
	}
	wantRLAllow(t, s, "ip:5.5.5.5", cfg)
}

func TestSQLRateLimit_BlockExpiry(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:6.6.6.6', $1)", time.Now().Add(-time.Minute).UnixMilli())
	wantRLAllow(t, s, "ip:6.6.6.6", rlTestConfig())
}

func TestSQLRateLimit_StoreErrorFailsClosed(t *testing.T) {
	s, db := newRLStore(t)
	wantRLAllow(t, s, "ip:7.7.7.7", rlTestConfig())
	_ = db.Close()
	rl := NewRateLimiter(RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour, Store: s, Scope: "login_ip"})
	if ok, retry := rl.Allow("7.7.7.7"); ok || retry <= 0 {
		t.Fatalf("store error must fail closed with retry hint: ok=%v retry=%v", ok, retry)
	}
}

func TestSQLRateLimit_RecoversAfterTransientSchemaError(t *testing.T) {
	cfg := rlTestConfig()
	deadDB := sqltest.OpenMemory(t)
	_ = deadDB.Close()
	s := NewSQLRateLimitStore(deadDB, "auth_rate_limits")
	if ok, _, err := s.Allow(context.Background(), "login_ip|1.2.3.4", cfg); err == nil || ok {
		t.Fatalf("first Allow on dead DB: ok=%v err=%v", ok, err)
	}
	s.db = sqltest.OpenMemory(t)
	wantRLAllow(t, s, "login_ip|1.2.3.4", cfg)
}

func sweepMustPreserveSeed(t *testing.T, s *SQLRateLimitStore, db *sql.DB, seedKey, allowKey string, shortCfg RateLimiterConfig, failMsg string) {
	t.Helper()
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", seedKey, time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLAllow(t, s, allowKey, shortCfg)
	if n := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", seedKey); n != 1 {
		t.Fatalf("%s: %d remain, want 1", failMsg, n)
	}
}

func TestSQLRateLimit_SweepScopedNotCrossWindow(t *testing.T) {
	s, db := newRLStore(t)
	sweepMustPreserveSeed(t, s, db, "login_account|bob", "twofa|attacker",
		RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Hour, Scope: "twofa"},
		"short-window (1m) sweep deleted a long-window (1h) co-tenant's still-valid attempt")
}

func TestSQLRateLimit_ScopeSeparatorSweepPreservesLongWindow(t *testing.T) {
	s, db := newRLStore(t)
	longCfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Hour, BlockDuration: time.Hour, Scope: "shared|long"}
	longKey := ratelimit.NamespaceScope(longCfg.Scope) + "|victim"
	wantRLAllow(t, s, longKey, longCfg)
	pgExec(t, db, "UPDATE auth_rate_limits_attempts SET attempted_at_ms = $1 WHERE rl_key = $2", time.Now().Add(-30*time.Minute).UnixMilli(), longKey)
	s.mu.Lock()
	s.lastSweep["shared"] = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	shortCfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Minute, BlockDuration: time.Hour, Scope: "shared"}
	wantRLAllow(t, s, ratelimit.NamespaceScope(shortCfg.Scope)+"|long|victim", shortCfg)
	if n := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", longKey); n != 1 {
		t.Fatalf("colliding scope sweep removed long-window attempt: %d remain, want 1", n)
	}
}

func TestSQLRateLimit_SweepNotStarvedByBusyScope(t *testing.T) {
	s, db := newRLStore(t)
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	for i := range 50 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", fmt.Sprintf("password_reset|bot-%d", i), old)
	}
	cfg := func(scope string) RateLimiterConfig {
		return RateLimiterConfig{MaxAttempts: 100, Window: time.Minute, BlockDuration: time.Hour, Scope: scope}
	}
	wantRLAllow(t, s, "login_ip|x", cfg("login_ip"))
	wantRLAllow(t, s, "password_reset|user", cfg("password_reset"))
	if n := countRows(t, db, `auth_rate_limits_attempts WHERE rl_key LIKE 'password_reset|%'`); n != 1 {
		t.Fatalf("busy scope starved password_reset GC: %d remain, want 1", n)
	}
}

func TestSQLRateLimit_SweepEscapesScopeMetacharacters(t *testing.T) {
	s, db := newRLStore(t)
	sweepMustPreserveSeed(t, s, db, "abc|victim", "a_c|attacker",
		RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Hour, Scope: "a_c"},
		"unescaped LIKE metacharacter in scope deleted a sibling scope's row")
}

func TestSQLRateLimit_PipeInKeyCannotCrossScope(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 2, Window: time.Hour, BlockDuration: time.Hour, Store: s}
	login, twofa := newScopedRateLimiter(cfg, "login_ip"), newScopedRateLimiter(cfg, "twofa")
	login.Allow("twofa|victim")
	login.Allow("twofa|victim")
	if ok, _ := login.Allow("twofa|victim"); ok {
		t.Fatal("login budget should be exhausted")
	}
	for i := range 2 {
		if ok, _ := twofa.Allow("victim"); !ok {
			t.Fatalf("2FA budget attempt %d touched by login-scope attack", i+1)
		}
	}
}

func TestSQLRateLimit_RejectsBadTableName(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("NewSQLRateLimitStore must panic on unsafe table name")
		}
	}()
	NewSQLRateLimitStore(nil, "limits; DROP TABLE users --")
}

func TestSQLRateLimit_WindowBoundaryAttempt(t *testing.T) {
	s, db := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:boundary', $1)", time.Now().Add(-cfg.Window).UnixMilli())
	wantRLAllow(t, s, "ip:boundary", cfg)
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:inwindow', $1)", time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLBlock(t, s, "ip:inwindow", cfg)
}

func TestSQLRateLimit_BlockExpiryResetsBudget(t *testing.T) {
	s, db := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:reset', $1)", time.Now().Add(-time.Minute).UnixMilli())
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:reset', $1)", time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLAllow(t, s, "ip:reset", cfg)
	if blocks := countRows(t, db, "auth_rate_limits WHERE rl_key = 'ip:reset'"); blocks != 0 {
		t.Errorf("expired block row survived: %d remain", blocks)
	}
}

func TestSQLRateLimit_BlockBoundaryClears(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:edge', $1)", time.Now().UnixMilli())
	wantRLAllow(t, s, "ip:edge", rlTestConfig())
}

func assertBurstCapped(t *testing.T, stores []*SQLRateLimitStore) {
	t.Helper()
	cfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Minute, BlockDuration: 15 * time.Minute, Scope: "twofa"}
	for trial := range 5 {
		key := fmt.Sprintf("twofa|203.0.113.%d", trial+1)
		var admitted atomic.Int64
		runConcurrent(50, func(i int) {
			ok, _, err := stores[i%len(stores)].Allow(context.Background(), key, cfg)
			if err != nil {
				t.Errorf("Allow: %v", err)
				return
			}
			if ok {
				admitted.Add(1)
			}
		})
		if got := admitted.Load(); got > int64(cfg.MaxAttempts) {
			t.Fatalf("trial %d: %d of 50 admitted, MaxAttempts=%d", trial, got, cfg.MaxAttempts)
		}
		for _, s := range stores {
			wantRLBlock(t, s, key, cfg)
		}
	}
}

func TestSQLRateLimitBurstCappedSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rl.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
		okErr(t, err)
		db.SetMaxOpenConns(16)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	a, b := NewSQLRateLimitStore(open(), "auth_rate_limits"), NewSQLRateLimitStore(open(), "auth_rate_limits")
	okErr(t, a.EnsureSchema(context.Background()))
	assertBurstCapped(t, []*SQLRateLimitStore{a, b})
}

func TestSQLRateLimitExpiryKeepsNewerAttempts(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:8.8.8.8', $1)", time.Now().Add(-time.Minute).UnixMilli())
	after := time.Now().Add(-30 * time.Second).UnixMilli()
	for range 3 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:8.8.8.8', $1)", after)
	}
	wantRLBlock(t, s, "ip:8.8.8.8", rlTestConfig())
}

func openPGRLStore(t *testing.T, prefix string, maxConns int) (func() *sql.DB, string) {
	t.Helper()
	dsn, _, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skip("TEST_POSTGRES_DSN not set")
	}
	open := func() *sql.DB {
		db, err := sql.Open("postgres", dsn)
		okErr(t, err)
		if maxConns > 0 {
			db.SetMaxOpenConns(maxConns)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	table := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	t.Cleanup(func() {
		db := open()
		_, _ = db.Exec("DROP TABLE IF EXISTS " + table)
		_, _ = db.Exec("DROP TABLE IF EXISTS " + table + "_attempts")
	})
	return open, table
}

func TestSQLRateLimitBurstCappedPostgres(t *testing.T) {
	open, table := openPGRLStore(t, "rl_burst", 20)
	a, b := NewSQLRateLimitStore(open(), table), NewSQLRateLimitStore(open(), table)
	okErr(t, a.EnsureSchema(context.Background()))
	assertBurstCapped(t, []*SQLRateLimitStore{a, b})
}

func TestSQLRateLimitSweepClearsAttemptsUnderExpiredBlock(t *testing.T) {
	s, db := newRLStore(t)
	checkSweepClearsCoveredAttempts(t, s, db, "auth_rate_limits")
}

func TestSQLRateLimitSweepClearsAttemptsUnderExpiredBlockPostgres(t *testing.T) {
	open, table := openPGRLStore(t, "rl_sweep", 0)
	db := open()
	s := NewSQLRateLimitStore(db, table)
	okErr(t, s.EnsureSchema(context.Background()))
	checkSweepClearsCoveredAttempts(t, s, db, table)
}

func checkSweepClearsCoveredAttempts(t *testing.T, s *SQLRateLimitStore, db *sql.DB, table string) {
	t.Helper()
	cfg := RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Minute, Scope: "login_ip"}
	key, other := "login_ip|203.0.113.9", "login_ip|203.0.113.10"
	attemptAt, blockedUntil := time.Now().Add(-10*time.Minute).UnixMilli(), time.Now().Add(-9*time.Minute).UnixMilli()
	qBlocks, qAttempts := query.QuoteFolded(table), query.QuoteFolded(table+"_attempts")
	for _, k := range []string{key, other} {
		for range 4 {
			pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, attempted_at_ms) VALUES ($1, $2)", qAttempts), k, attemptAt)
		}
		pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, blocked_until_ms) VALUES ($1, $2)", qBlocks), k, blockedUntil)
	}
	pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, attempted_at_ms) VALUES ($1, $2)", qAttempts), other, time.Now().Add(-time.Minute).UnixMilli())
	wantRLAllow(t, s, "login_ip|198.51.100.1", cfg)
	wantRLAllow(t, s, key, cfg)
	if left := countRows(t, db, table+"_attempts WHERE rl_key = $1", other); left != 1 {
		t.Errorf("sweep left %d attempts for other key, want 1", left)
	}
}

func checkRLScopeCaseParity(t *testing.T, db *sql.DB) {
	t.Helper()
	store := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, store.EnsureSchema(context.Background()))
	scope := "login_é%|"
	keys := []string{
		ratelimit.NamespaceScope(scope) + "|covered",
		ratelimit.NamespaceScope("Login_é%|") + "|covered",
	}
	seedRLCaseKeys(t, db, keys, time.Now())
	cfg := RateLimiterConfig{Scope: scope, MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
	wantRLAllow(t, store, ratelimit.NamespaceScope(scope)+"|sweep", cfg)
	for i, key := range keys {
		attempts := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", key)
		blocks := countRows(t, db, "auth_rate_limits WHERE rl_key = $1", key)
		if want := 1 + 2*i; attempts != want || blocks != i {
			t.Errorf("%q kept %d attempts and %d blocks; want %d and %d", key, attempts, blocks, want, i)
		}
	}
}

func seedRLCaseKeys(t *testing.T, db *sql.DB, keys []string, now time.Time) {
	t.Helper()
	for _, key := range keys {
		for _, at := range []time.Time{now.Add(-time.Hour), now.Add(-20 * time.Second), now.Add(-time.Second)} {
			pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", key, at.UnixMilli())
		}
		pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ($1, $2)", key, now.Add(-10*time.Second).UnixMilli())
	}
}

func TestRateLimitScopeCaseParity(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		_, db := newRLStore(t)
		checkRLScopeCaseParity(t, db)
	})
	t.Run("postgres", func(t *testing.T) { checkRLScopeCaseParity(t, pgtest.DB(t)) })
}

// ─── shared test doubles, managers & error helpers ──────────────────────────

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustOK[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type fakeSessionStore struct {
	get func(ctx context.Context, token string) (*Session, error)
}

func (f *fakeSessionStore) Create(context.Context, string, time.Duration) (*Session, error) {
	return nil, errors.New("not used")
}
func (f *fakeSessionStore) Get(ctx context.Context, token string) (*Session, error) {
	return f.get(ctx, token)
}
func (f *fakeSessionStore) Delete(context.Context, string) error { return nil }
func (f *fakeSessionStore) Cleanup(context.Context) (int, error) { return 0, nil }

type fakeUserStore struct {
	findByID func(ctx context.Context, id string) (User, error)
}

func (f *fakeUserStore) FindByEmail(context.Context, string) (User, string, error) {
	return nil, "", ErrUserNotFound
}
func (f *fakeUserStore) FindByID(ctx context.Context, id string) (User, error) {
	return f.findByID(ctx, id)
}
func (f *fakeUserStore) CreateUser(context.Context, string, string, []string) (User, error) {
	return nil, errors.New("not used")
}
func (f *fakeUserStore) UpdateRoles(context.Context, string, []string) error { return nil }

func newTestManagerWithStores(t *testing.T, sess SessionStore, user UserStore) *AuthManager {
	t.Helper()
	return newAuthRig(t, rigSessionStore(sess), rigUserStore(user), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "test_session"
	})).mgr
}

func newMultiTenantTestMgr(t *testing.T) *AuthManager {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "tenant-test"
		c.UserStore = NewEntityUserStore(db, "users")
		c.SessionStore = NewEntitySessionStore(db, "sessions")
		c.SessionTTL, c.SessionCookie = time.Hour, "inner_tenant_session"
	})).mgr
}

// ─── session middleware: credential, multitenant, observability ──────────────

func TestExternalSessionMiddleware(t *testing.T) {
	user := &BasicUser{ID: "alice", Roles: []string{"editor"}}
	var lookupErr error
	source := func(*http.Request) (ExternalSession, error) {
		return ExternalSession{ID: "issuer/login-1", Resolve: func(ctx context.Context) (User, error) {
			if handler.GetTenantID(ctx) != "origin" {
				t.Error("external lookup lost the original tenant")
			}
			return user, lookupErr
		}}, nil
	}
	var bound context.Context
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound = r.Context()
		w.WriteHeader(http.StatusNoContent)
	})
	guard := RequireSession()(RequireRole("editor")(final))
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	h := ExternalSessionMiddleware(source, WithSessionLogger(logger))(guard)
	outer := withCtx(func(ctx context.Context) context.Context {
		ctx = handler.SetTenantID(ctx, "origin")
		ctx = handler.SetUser(ctx, &BasicUser{ID: "outer", Roles: []string{"editor"}})
		return context.WithValue(ctx, sessionAssuranceKey{}, sessionAssurance{verified: true})
	})
	mustStatus(t, serveReq(h, "GET", "/", nil, outer), http.StatusNoContent)
	if GetCurrentUser(bound) != user {
		t.Fatal("external session did not bind the verified user")
	}
	if subject, ok := owner.Get(bound); !ok || subject != "alice" {
		t.Fatal("owner scope did not use the external identity")
	}
	digest := handler.Credential(bound)
	if _, verified := SessionManager(bound); verified || digest == "" || strings.Contains(digest, "login-1") {
		t.Fatal("external identity inherited assurance or exposed its sign-in ID")
	}
	user = &BasicUser{ID: "alice"}
	fresh, ok := handler.RecheckPrincipal(handler.SetTenantID(bound, "resolved"))
	if !ok || GetCurrentUser(fresh) != user || handler.Credential(fresh) != digest || handler.GetTenantID(fresh) != "resolved" {
		t.Fatal("refresh lost the current user, credential or downstream tenant")
	}
	mustStatus(t, serveReq(h, "GET", "/", nil, outer), http.StatusForbidden)
	lookupErr = errors.New("provider unavailable for issuer/login-1")
	if _, ok := handler.RecheckPrincipal(fresh); ok {
		t.Error("provider error retained stream access")
	}
	mustStatus(t, serveReq(h, "GET", "/", nil, outer), http.StatusServiceUnavailable)
	if out := logs.String(); !strings.Contains(out, "recheck") || !strings.Contains(out, "lookup") || strings.Contains(out, "login-1") {
		t.Errorf("expected safe lookup and recheck diagnostics, got %q", out)
	}
	lookupErr = nil
	user = &BasicUser{ID: "bob"}
	if _, ok := handler.RecheckPrincipal(fresh); ok {
		t.Error("stream changed owners")
	}
	user = nil
	if _, ok := handler.RecheckPrincipal(bound); ok {
		t.Error("revoked session retained stream access")
	}
	mustStatus(t, serveReq(h, "GET", "/", nil, outer), http.StatusUnauthorized)
}

func TestExternalSessionSource(t *testing.T) {
	outer := withCtx(func(ctx context.Context) context.Context {
		return handler.SetCredential(handler.SetUser(ctx, &BasicUser{ID: "outer"}), "other")
	})
	check := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if GetCurrentUser(r.Context()) != nil || handler.Credential(r.Context()) != "" {
			t.Error("anonymous request retained an outer identity")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, tc := range []struct {
		name    string
		session ExternalSession
		err     error
		status  int
	}{
		{"anonymous", ExternalSession{}, nil, 204},
		{"no resolver", ExternalSession{ID: "x"}, nil, 503},
		{"no user ID", ExternalSession{ID: "x", Resolve: func(context.Context) (User, error) { return &BasicUser{}, nil }}, nil, 503},
		{"provider error", ExternalSession{}, errors.New("provider"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mw := ExternalSessionMiddleware(func(*http.Request) (ExternalSession, error) {
				return tc.session, tc.err
			})
			mustStatus(t, serveReq(mw(check), "GET", "/", nil, outer), tc.status)
		})
	}
}

func TestSessionMiddlewareNamesTheSignIn(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.JWTSecret, c.SessionCookie = "test", "s"
		c.UserStore, c.SessionStore = newMultiTenantTestMgr(t).UserStore(), NewMemorySessionStore()
	}))
	user := mustOK(r.mgr.UserStore().CreateUser(t.Context(), "alice@example.com", "x", nil))(t)
	name := func(token string) (got string) {
		opts := []reqOption{withCtx(func(ctx context.Context) context.Context {
			return handler.SetCredential(handler.SetUser(ctx, &BasicUser{ID: "outer"}), "outer")
		})}
		if token != "" {
			opts = append(opts, withCookie(&http.Cookie{Name: r.mgr.Config().SessionCookie, Value: token}))
		}
		serveReq(SessionMiddleware(r.mgr)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			got = handler.Credential(req.Context())
		})), http.MethodGet, "/", nil, opts...)
		return got
	}
	var names []string
	for range 2 {
		sess, _ := r.mintSession(user.GetID())
		n := name(sess.Token)
		if n == "" || n != name(sess.Token) || strings.Contains(n, sess.Token) {
			t.Fatalf("a sign-in is named %q", n)
		}
		names = append(names, n)
	}
	if names[0] == names[1] {
		t.Error("two sign-ins of one user have one name")
	}
	if n := name(""); n != "" {
		t.Errorf("an anonymous request keeps the name %q", n)
	}
}

func runInnerMiddlewareWithOuterUser(mgr *AuthManager, opts ...reqOption) User {
	outer := &BasicUser{ID: "outer-user", Email: "outer@example.com"}
	var seen User
	h := SessionMiddleware(mgr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetCurrentUser(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	all := append([]reqOption{withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, outer) })}, opts...)
	serveReq(h, http.MethodGet, "/inner", nil, all...)
	return seen
}

func TestSessionMiddleware_ClearsUserOnAnonymousFallthrough(t *testing.T) {
	if seen := runInnerMiddlewareWithOuterUser(newMultiTenantTestMgr(t)); seen != nil {
		t.Errorf("IDENTITY LEAK: inner handler saw outer user %+v", seen)
	}
}

func TestSessionMiddleware_ClearsUserOnStoreError(t *testing.T) {
	mgr := newTestManagerWithStores(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
	)
	if seen := runInnerMiddlewareWithOuterUser(mgr, withCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: "anything"})); seen != nil {
		t.Errorf("IDENTITY LEAK on store-error: handler saw %+v", seen)
	}
}

func TestUnreadSessionIsNotNobody(t *testing.T) {
	away := errors.New("the database is away")
	session := func(context.Context, string) (*Session, error) { return &Session{UserID: "ana"}, nil }
	for name, c := range map[string]struct {
		session func(context.Context, string) (*Session, error)
		user    error
		known   bool
	}{
		"no such session":           {func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }, nil, true},
		"no such user":              {session, ErrUserNotFound, true},
		"the session store is away": {func(context.Context, string) (*Session, error) { return nil, away }, nil, false},
		"the user store is away":    {session, away, false},
		"one cookie of two is unknown": {func(_ context.Context, token string) (*Session, error) {
			return nil, map[string]error{"a": away, "b": ErrSessionNotFound}[token]
		}, nil, false},
	} {
		mgr := newTestManagerWithStores(t, &fakeSessionStore{get: c.session},
			&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, c.user }})
		cn := mgr.Config().SessionCookie
		var user User
		known := !c.known
		h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			user = GetCurrentUser(r.Context())
			_, known = handler.RecheckPrincipal(r.Context())
		}))
		serveReq(h, http.MethodGet, "/", nil, withCookies(&http.Cookie{Name: cn, Value: "a"}, &http.Cookie{Name: cn, Value: "b"}))
		if user != nil || known != c.known {
			t.Errorf("%s: user=%v known=%v, want nil/%v", name, user, known, c.known)
		}
	}
}

func runSessionMWWithLog(t *testing.T, sess SessionStore, user UserStore, level slog.Level, tok string) string {
	t.Helper()
	var sink bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: level}))
	mgr := newTestManagerWithStores(t, sess, user)
	h := SessionMiddleware(mgr, WithSessionLogger(logger))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serveReq(h, http.MethodGet, "/", nil, withCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: tok}))
	return sink.String()
}

func TestSessionMiddleware_LogsStoreError(t *testing.T) {
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, errors.New("connection refused") }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
		slog.LevelDebug, "anything",
	)
	low := strings.ToLower(out)
	if !strings.Contains(low, "session") || !strings.Contains(low, "warn") || !strings.Contains(out, "connection refused") {
		t.Errorf("expected WARN session log with 'connection refused', got: %q", out)
	}
}

func TestSessionMiddleware_LogsUserStoreError(t *testing.T) {
	sess := &Session{Token: "tok", UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)}
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return sess, nil }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, errors.New("db pool drained") }},
		slog.LevelDebug, "tok",
	)
	if !strings.Contains(out, "db pool drained") {
		t.Errorf("user-store error not logged: %q", out)
	}
}

func TestSessionMiddleware_NotFoundIsNotLouder(t *testing.T) {
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
		slog.LevelWarn, "expired",
	)
	if out != "" {
		t.Errorf("expired session emitted WARN-or-above noise: %q", out)
	}
}

func TestSessionMiddleware_PanicsOnNilUserStore(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil UserStore")
		}
	}()
	_ = SessionMiddleware(New(AuthConfig{
		JWTSecret:    "x",
		SessionStore: &fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
	}))
}

func TestSessionMiddleware_PanicsOnNilManager(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil mgr")
		}
	}()
	_ = SessionMiddleware(nil)
}

// ─── session rules & cookie shadowing ───────────────────────────────────────

func TestMemorySessionExpiredIsNotFound(t *testing.T) {
	st := NewMemorySessionStore()
	sess := mustOK(st.Create(context.Background(), "u1", time.Millisecond))(t)
	time.Sleep(5 * time.Millisecond)
	if _, err := st.Get(context.Background(), sess.Token); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expired session Get = %v, want ErrSessionNotFound", err)
	}
}

func TestRequireSession_RedirectOnlyForHTML(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", "text/html;q=0.9, */*"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("HTML request = %d %q, want 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	wantCode(t, serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", "application/json")), http.StatusUnauthorized)
}

func TestRequireSessionRedirectsForSplitAccept(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.NotFoundHandler())
	rec := serveReq(h, http.MethodGet, "/x", nil, func(r *http.Request) {
		r.Header.Add("Accept", "application/json")
		r.Header.Add("Accept", "text/html")
	})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/login" {
		t.Errorf("split Accept: got %d %q, want 303 /login", rec.Code, loc)
	}
}

func TestRequestSessionPrefersRequestedKind(t *testing.T) {
	r := newAuthRig(t)
	full, cFull := r.mintSession("u1")
	pend, cPend := r.mintSession("u1")
	_ = r.sessions.(*MemorySessionStore).MarkPendingTwoFactor(context.Background(), pend.Token)
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.AddCookie(cFull)
	req.AddCookie(cPend)
	if s, err := r.mgr.requestSession(req, true); err != nil || s.Token != pend.Token {
		t.Errorf("preferPending picked %+v, %v", s, err)
	}
	if s, err := r.mgr.requestSession(req, false); err != nil || s.Token != full.Token {
		t.Errorf("non-pending picked %+v, %v", s, err)
	}
}

func TestRequireSessionMixedCaseHTML(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, tc := range []struct {
		accept string
		want   int
	}{
		{"application/json, Text/HTML; charset=utf-8", http.StatusSeeOther},
		{"Application/XHTML+XML", http.StatusSeeOther},
		{"text/html;q=0", http.StatusSeeOther},
		{`application/json; profile="unterminated, text/html`, http.StatusSeeOther},
		{"", http.StatusUnauthorized},
		{"*/*", http.StatusUnauthorized},
	} {
		wantCode(t, serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", tc.accept)), tc.want)
	}
}

func TestSessionReadsTryEveryCookieCandidate(t *testing.T) {
	mgr := newMultiTenantTestMgr(t)
	user := mustOK(mgr.UserStore().(*EntityUserStore).CreateUser(context.Background(), "shadow@example.com", "x", nil))(t)
	sess := mustOK(mgr.SessionStore().Create(context.Background(), user.GetID(), time.Hour))(t)
	cn := mgr.Config().SessionCookie
	shadowed := withCookies(&http.Cookie{Name: cn, Value: "stale-token-from-a-dead-deployment"}, &http.Cookie{Name: cn, Value: sess.Token})
	core := NewCorePlugin()
	mustNoErr(t, core.Init(mgr))

	t.Run("SessionMiddleware", func(t *testing.T) {
		var seen User
		h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = GetCurrentUser(r.Context()) }))
		serveReq(h, http.MethodGet, "/", nil, shadowed)
		if seen == nil || seen.GetID() != user.GetID() {
			t.Fatalf("valid session shadowed by stale duplicate: got %+v", seen)
		}
	})
	t.Run("me handler", func(t *testing.T) {
		wantCode(t, serveReq(http.HandlerFunc(core.meHandler()), http.MethodGet, "/auth/me", nil, shadowed), http.StatusOK)
	})
	t.Run("logout revokes every candidate", func(t *testing.T) {
		sess2 := mustOK(mgr.SessionStore().Create(context.Background(), user.GetID(), time.Hour))(t)
		serveReq(http.HandlerFunc(core.logoutHandler()), http.MethodPost, "/auth/logout", nil,
			withCookies(&http.Cookie{Name: cn, Value: sess.Token}, &http.Cookie{Name: cn, Value: sess2.Token}))
		for i, tok := range []string{sess.Token, sess2.Token} {
			if s, err := mgr.SessionStore().Get(context.Background(), tok); err == nil && s != nil {
				t.Errorf("logout left session %d alive", i+1)
			}
		}
	})
}

// ─── arrival hop writer & locale prefixes ───────────────────────────────────

type failingHopFlush struct{ *httptest.ResponseRecorder }

func (failingHopFlush) FlushError() error { return io.ErrClosedPipe }

func TestArrivalWriterFlushResult(t *testing.T) {
	w := &arrivalHopWriter{ResponseWriter: failingHopFlush{httptest.NewRecorder()}}
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe || !w.wrote {
		t.Fatalf("flush = %v, wrote = %t", err, w.wrote)
	}
	w.hopped = true
	mustNoErr(t, http.NewResponseController(w).Flush())
}

func underLocalePrefix(t *testing.T, h http.Handler) http.Handler {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("es", oauthHopContinue.Key(), i18n.Message{Text: "Continuar"})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	app.Router().NotFound(h)
	return app.Router()
}

type linkHopPages struct{ *recordPages }

func (linkHopPages) Hop(w http.ResponseWriter, _ *http.Request, d HopPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html><title>hop</title><a href="`+html.EscapeString(d.Target)+`">go</a>`)
}

var (
	hopBodyURL    = regexp.MustCompile(`(?:href="|http-equiv="refresh" content="0;url=)([^"]*)"`)
	hopRefreshURL = regexp.MustCompile(`^0;url=(.*)$`)
)

func hopBodyURLs(body string) []string {
	var urls []string
	for _, b := range hopBodyURL.FindAllStringSubmatch(body, -1) {
		urls = append(urls, html.UnescapeString(b[1]))
	}
	return urls
}

func assertAllHopURLsEqual(t *testing.T, w *httptest.ResponseRecorder, want, label string) {
	t.Helper()
	m := hopRefreshURL.FindStringSubmatch(w.Header().Get("Refresh"))
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("got %d Refresh %q, want hop page: %s", w.Code, w.Header().Get("Refresh"), w.Body.String())
	}
	urls := append([]string{m[1]}, hopBodyURLs(w.Body.String())...)
	if len(urls) < 2 {
		t.Fatalf("hop page carries no URL: %s", w.Body.String())
	}
	for _, u := range urls {
		if u != want {
			t.Fatalf("%s = %q, want %q\nRefresh: %s\n%s", label, u, want, w.Header().Get("Refresh"), w.Body.String())
		}
	}
}

type localeHopSite struct {
	name  string
	build func(t *testing.T, pages Pages) (http.Handler, *http.Request, string)
}

func crossSiteNavReq(target string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range navigation("cross-site") {
		req.Header[k] = v
	}
	return req
}

func localeHopSites() []localeHopSite {
	verifyLink := func(t *testing.T, pages Pages) (*claimRig, string) {
		c := newClaimRig(t)
		c.mgr.config.Pages = pages
		const email, pw = "owner@example.com", "owner-chosen-pw-1"
		c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
		wantCode(t, c.json("/auth/send-verification", map[string]string{}, c.login(email, pw)), http.StatusOK)
		_, body := c.verifies.snapshot()
		return c, "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))
	}
	return []localeHopSite{
		{"session arrival", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			r := newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) { c.Pages = pages }))
			const target = "/app/orders?status=open&q=two%20words"
			return SessionMiddleware(r.mgr, WithSessionLogger(nil))(RequireSession()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "orders")
			}))), crossSiteNavReq(target), target
		}},
		{"email verification", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			c, link := verifyLink(t, pages)
			return c.r, crossSiteNavReq(link), link
		}},
		{"email verification without fetch metadata", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			c, link := verifyLink(t, pages)
			return c.r, httptest.NewRequest(http.MethodGet, link, nil), link + "&gofastr_hop=1"
		}},
		{"oauth sign-in callback", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			prov := &hookOAuthProvider{name: "mock", authURL: "https://idp.example/authorize", token: &OAuth2Token{AccessToken: "at"}, info: &OAuth2UserInfo{ID: "idp-1", Email: "new@example.com", EmailVerified: true}}
			r := newAuthRig(t,
				rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.UserStore = newLinkingUserStore(); c.Pages = pages }),
				rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-secret-key-state"})),
			)
			req := startedFlow(t, r.router)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			return r.router, req, "/"
		}},
		{"oauth link callback", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			_, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov", Email: "owner@example.com", Provider: "stub", EmailVerified: true})
			mgr.config.Pages = pages
			sess := mustOK(mgr.SessionStore().Create(context.Background(), store.preExistingUser("owner@example.com").GetID(), time.Hour))(t)
			w := serveReq(r, http.MethodGet, "/auth/oauth/stub/link", nil, withCookie(&http.Cookie{Name: "session_id", Value: sess.Token}))
			loc, _ := url.Parse(w.Header().Get("Location"))
			target := "/auth/oauth/stub/callback?state=" + url.QueryEscape(loc.Query().Get("state")) + "&code=c"
			req := crossSiteNavReq(target)
			for _, c := range w.Result().Cookies() {
				req.AddCookie(c)
			}
			return r, req, target
		}},
	}
}

func checkLocaleHopVariant(t *testing.T, site localeHopSite, pages Pages) {
	t.Helper()
	h, req, want := site.build(t, pages)
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, req.Clone(req.Context()))
	assertAllHopURLsEqual(t, plain, want, "unprefixed hop URL")

	h, req, want = site.build(t, pages)
	req.URL.Path = "/es" + req.URL.Path
	rec := httptest.NewRecorder()
	underLocalePrefix(t, h).ServeHTTP(rec, req)
	assertAllHopURLsEqual(t, rec, "/es"+strings.TrimSuffix(want, "/"), "hop URL under /es")
}

func TestHopKeepsLocalePrefix(t *testing.T) {
	variants := []struct {
		name  string
		pages Pages
	}{{"plain page", nil}, {"host page", linkHopPages{&recordPages{}}}}
	for _, site := range localeHopSites() {
		for _, pv := range variants {
			t.Run(site.name+"/"+pv.name, func(t *testing.T) { checkLocaleHopVariant(t, site, pv.pages) })
		}
	}
}

func TestPrefixedHopIsNoOpenRedirect(t *testing.T) {
	r := newAuthRig(t, rigCore())
	h := underLocalePrefix(t, SessionMiddleware(r.mgr, WithSessionLogger(nil))(RequireSession()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
	hops := 0
	for _, path := range []string{"/es//evil.example/x", "/es/%2Fevil.example/x", `/es/\evil.example/x`, "/es/https:/evil.example"} {
		req := crossSiteNavReq("/")
		req.URL.Path = path
		if strings.Contains(path, "%2F") {
			req.URL.Path, req.URL.RawPath = "/es//evil.example/x", path
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, u := range append(hopBodyURLs(rec.Body.String()), strings.TrimPrefix(rec.Header().Get("Refresh"), "0;url=")) {
			if u == "" {
				continue
			}
			hops++
			if !strings.HasPrefix(u, "/es/") || strings.HasPrefix(u, "/es//") {
				t.Errorf("SECURITY: %q hopped to %q (status %d)", path, u, rec.Code)
			}
		}
	}
	if hops == 0 {
		t.Fatal("no path hopped")
	}
}

func TestSessionStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) SessionStore{
		"memory": func(*testing.T) SessionStore { return NewMemorySessionStore() },
		"entity": func(t *testing.T) SessionStore {
			s := NewEntitySessionStore(sqltest.OpenMemory(t), "sessions")
			okErr(t, s.EnsureSchema(context.Background()))
			return s
		},
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			a, b, c := checkSessionCreateAndGet(t, s)
			checkSessionTwoFAFlags(t, s, a, c)
			checkSessionDeleteAndCleanup(t, s, b)
		})
	}
}

func checkSessionCreateAndGet(t *testing.T, s SessionStore) (a, b, c *Session) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Create(ctx, "u1", -time.Hour); err == nil {
		t.Error("a negative ttl minted a session")
	}
	var err error
	a, err = s.Create(ctx, "u1", time.Hour)
	okErr(t, err)
	b, _ = s.Create(ctx, "u1", time.Hour)
	c, _ = s.Create(ctx, "u2", time.Hour)
	if got, err := s.Get(ctx, a.Token); err != nil || got.UserID != "u1" || got.TwoFactorVerified || got.PendingTwoFactor {
		t.Fatalf("get = %+v, %v", got, err)
	}
	_, err = s.Get(ctx, "unknown")
	wantIs(t, err, ErrSessionNotFound)
	return a, b, c
}

func checkSessionTwoFAFlags(t *testing.T, s SessionStore, a, c *Session) {
	t.Helper()
	ctx := context.Background()
	okErr(t, s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, a.Token))
	okErr(t, s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, c.Token))
	if got, _ := s.Get(ctx, a.Token); !got.PendingTwoFactor || got.TwoFactorVerified {
		t.Errorf("after MarkPendingTwoFactor = %+v", got)
	}
	okErr(t, s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, a.Token))
	if got, _ := s.Get(ctx, a.Token); got.PendingTwoFactor || !got.TwoFactorVerified {
		t.Errorf("after MarkTwoFactorVerified = %+v", got)
	}
	okErr(t, s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, "unknown"))
	if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u1"); n != 0 || err != nil {
		t.Errorf("DeletePendingByUser(u1) = %d, %v; want 0", n, err)
	}
	if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u2"); n != 1 || err != nil {
		t.Errorf("DeletePendingByUser(u2) = %d, %v; want 1", n, err)
	}
}

func checkSessionDeleteAndCleanup(t *testing.T, s SessionStore, b *Session) {
	t.Helper()
	ctx := context.Background()
	okErr(t, s.Delete(ctx, b.Token))
	_, err := s.Get(ctx, b.Token)
	wantIs(t, err, ErrSessionNotFound)
	okErr(t, s.Delete(ctx, b.Token))
	d, _ := s.Create(ctx, "u3", time.Hour)
	if n, err := s.(SessionUserPurger).DeleteByUser(ctx, "u1"); n != 1 || err != nil {
		t.Errorf("DeleteByUser(u1) = %d, %v; want 1", n, err)
	}
	_, err = s.Get(ctx, d.Token)
	okErr(t, err)
	if n, err := s.Cleanup(ctx); n != 0 || err != nil {
		t.Errorf("Cleanup with nothing expired = %d, %v", n, err)
	}
}

func TestTwoFAStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) TwoFAStore{
		"memory": func(*testing.T) TwoFAStore { return NewMemoryTwoFAStore() },
		"entity": func(t *testing.T) TwoFAStore { return newTwoFAStore(t) },
	}
	codes := []string{hashCode(t, "aaaa-1111"), hashCode(t, "bbbb-2222")}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			checkTwoFACAS(t, s, codes)
			checkTwoFABackupConsume(t, s, codes)
			checkTwoFASetAndDelete(t, s, codes)
		})
	}
}

func checkTwoFACAS(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx, cas := context.Background(), s.(TwoFAStateSwapper)
	if got, err := s.GetTwoFA(ctx, "u1"); got != nil || err != nil {
		t.Fatalf("unenrolled = %+v, %v", got, err)
	}
	first := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes)}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", nil, first); !ok || err != nil {
		t.Fatalf("insert CAS = %v, %v", ok, err)
	}
	if ok, _ := cas.CompareAndSwapTwoFA(ctx, "u1", nil, first); ok {
		t.Error("a nil expect overwrote a stored state")
	}
	first.BackupCodes[0] = "tampered"
	got, err := s.GetTwoFA(ctx, "u1")
	if err != nil || got == nil || got.Secret != "JBSWY3DPEHPK3PXP" || !slices.Equal(got.BackupCodes, codes) {
		t.Fatalf("after insert = %+v, %v", got, err)
	}
	stale := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true}
	if ok, _ := cas.CompareAndSwapTwoFA(ctx, "u1", stale, &TwoFAState{}); ok {
		t.Error("a stale expect swapped")
	}
	next := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true, Verified: true, LastUsedStep: 7}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, next); !ok || err != nil {
		t.Fatalf("CAS = %v, %v", ok, err)
	}
}

func checkTwoFABackupConsume(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx, cas := context.Background(), s.(TwoFAStateSwapper)
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "aaaa-1111"); !ok || err != nil {
		t.Fatalf("consume = %v, %v", ok, err)
	}
	for _, tc := range []struct{ uid, code, msg string }{
		{"u1", "aaaa-1111", "a backup code redeemed twice"},
		{"u1", "zzzz-9999", "an unknown backup code redeemed"},
		{"u2", "bbbb-2222", "a code redeemed for a user with no 2FA"},
	} {
		if ok, _ := s.ConsumeBackupCode(ctx, tc.uid, tc.code); ok {
			t.Error(tc.msg)
		}
	}
	got, _ := s.GetTwoFA(ctx, "u1")
	if !got.Enabled || !got.Verified || got.LastUsedStep != 7 || !slices.Equal(got.BackupCodes, codes[1:]) {
		t.Errorf("after consume = %+v", got)
	}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, nil); !ok || err != nil {
		t.Fatalf("delete CAS = %v, %v", ok, err)
	}
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Errorf("after delete CAS = %+v", got)
	}
}

func checkTwoFASetAndDelete(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx := context.Background()
	set := &TwoFAState{Secret: "S", BackupCodes: slices.Clone(codes)}
	okErr(t, s.SetTwoFA(ctx, "u1", set))
	set.BackupCodes[0] = "tampered"
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got == nil || !slices.Equal(got.BackupCodes, codes) {
		t.Fatalf("after SetTwoFA = %+v, %v", got, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "u1"))
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Errorf("after DeleteTwoFA = %+v", got)
	}
}

func TestMagicLinkTokenStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) MagicLinkTokenStore{
		"memory": func(*testing.T) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() },
		"sql":    func(t *testing.T) MagicLinkTokenStore { return newSQLStore(t) },
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			checkMagicLinkLiveToken(t, s)
			checkMagicLinkExpiredAndCleanup(t, s)
		})
	}
}

func checkMagicLinkLiveToken(t *testing.T, s MagicLinkTokenStore) {
	t.Helper()
	ctx, peek := context.Background(), s.(MagicLinkTokenPeeker)
	live, err := s.CreateToken(ctx, "magiclink:a@example.com", time.Minute)
	okErr(t, err)
	for range 2 {
		if got, err := peek.PeekToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
			t.Fatalf("peek = %q, %v", got, err)
		}
	}
	if got, err := s.RedeemToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
		t.Fatalf("redeem = %q, %v", got, err)
	}
	_, err = s.RedeemToken(ctx, live)
	wantIs(t, err, ErrTokenNotFound)
	_, err = peek.PeekToken(ctx, live)
	wantIs(t, err, ErrTokenNotFound)
}

func checkMagicLinkExpiredAndCleanup(t *testing.T, s MagicLinkTokenStore) {
	t.Helper()
	ctx, peek := context.Background(), s.(MagicLinkTokenPeeker)
	expired, _ := s.CreateToken(ctx, "magiclink:b@example.com", -time.Minute)
	_, err := peek.PeekToken(ctx, expired)
	wantIs(t, err, ErrTokenNotFound)
	_, err = s.RedeemToken(ctx, expired)
	wantIs(t, err, ErrTokenNotFound)
	old, _ := s.CreateToken(ctx, "magiclink:c@example.com", -time.Minute)
	if n, err := s.Cleanup(ctx); n != 1 || err != nil {
		t.Errorf("Cleanup = %d, %v; want 1", n, err)
	}
	_, err = s.RedeemToken(ctx, old)
	wantIs(t, err, ErrTokenNotFound)
	_, err = s.RedeemToken(ctx, "unknown")
	wantIs(t, err, ErrTokenNotFound)
}

func TestParseArgon2PHCRefusesMalformedHashes(t *testing.T) {
	salt, key := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef")), base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	p, ok := parseArgon2PHC("$argon2id$v=19$m=65536,t=3,p=2$" + salt + "$" + key)
	if !ok || p.memory != 65536 || p.time != 3 || p.threads != 2 || string(p.salt) != "0123456789abcdef" || len(p.key) != 32 {
		t.Fatalf("well-formed hash parsed as %+v, %v", p, ok)
	}
	for name, hash := range map[string]string{
		"five fields":       "$argon2id$v=19$m=65536,t=3,p=2$" + salt,
		"argon2i":           "$argon2i$v=19$m=65536,t=3,p=2$" + salt + "$" + key,
		"no version":        "$argon2id$19$m=65536,t=3,p=2$" + salt + "$" + key,
		"bare parameter":    "$argon2id$v=19$m65536,t=3,p=2$" + salt + "$" + key,
		"non-numeric value": "$argon2id$v=19$m=lots,t=3,p=2$" + salt + "$" + key,
		"salt not base64":   "$argon2id$v=19$m=65536,t=3,p=2$!!$" + key,
		"key not base64":    "$argon2id$v=19$m=65536,t=3,p=2$" + salt + "$!!",
		"zero time cost":    "$argon2id$v=19$m=65536,t=0,p=2$" + salt + "$" + key,
		"no memory cost":    "$argon2id$v=19$t=3,p=2$" + salt + "$" + key,
		"empty salt":        "$argon2id$v=19$m=65536,t=3,p=2$$" + key,
	} {
		if got, ok := parseArgon2PHC(hash); ok {
			t.Errorf("%s parsed as %+v", name, got)
		}
		if (Argon2Hasher{}).Verify("password", hash) {
			t.Errorf("%s verified a password", name)
		}
	}
}

type brokenHasher struct{ BcryptHasher }

func (brokenHasher) Hash(string) (string, error) { return "", errors.New("hasher down") }

func TestHashHelpersFallBackToBcrypt(t *testing.T) {
	prev := DefaultHasher
	t.Cleanup(func() { DefaultHasher = prev })
	if _, err := (BcryptHasher{}).Hash(""); !errors.Is(err, ErrPasswordEmpty) {
		t.Fatalf("empty password hashed: %v", err)
	}
	if dummyHashFor(nil) != dummyBcryptHash || dummyHashFor(brokenHasher{}) != dummyBcryptHash {
		t.Fatal("a missing or failing hasher did not fall back to the bcrypt timing hash")
	}
	for _, h := range []PasswordHasher{nil, brokenHasher{}} {
		DefaultHasher = h
		if placeholderPasswordHash() != passwordPlaceholderHash {
			t.Fatalf("placeholder under %T is not the bcrypt placeholder", h)
		}
	}
	if _, err := newPlaceholderHash(); err == nil {
		t.Fatal("a failing default hasher minted a placeholder")
	}
	DefaultHasher = nil
	if hash, err := newPlaceholderHash(); err != nil || !strings.HasPrefix(hash, "$2") || (BcryptHasher{}).Verify("", hash) {
		t.Fatalf("placeholder with no default hasher = %q, %v", hash, err)
	}
}

func TestArrivalWriterPassesThroughUntilItHops(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &arrivalHopWriter{ResponseWriter: rec, refused: func() bool { return true }}
	n, err := w.ReadFrom(strings.NewReader("streamed"))
	w.WriteHeader(http.StatusUnauthorized)
	if n != 8 || err != nil || rec.Body.String() != "streamed" || !w.wrote || w.hopped || rec.Code != http.StatusOK || w.Unwrap() != http.ResponseWriter(rec) {
		t.Fatalf("pass-through copied %d, %v: body %q, status %d, hopped %v", n, err, rec.Body, rec.Code, w.hopped)
	}
	rec = httptest.NewRecorder()
	w = &arrivalHopWriter{ResponseWriter: rec, hopped: true}
	w.WriteHeader(http.StatusTeapot)
	n, err = w.ReadFrom(strings.NewReader("discarded"))
	if n != 9 || err != nil || rec.Body.Len() != 0 || rec.Code != http.StatusOK || w.wrote {
		t.Fatalf("after the hop: copied %d, %v into %q with status %d", n, err, rec.Body, rec.Code)
	}
	ring, err := newAEADKeyRing([]byte("current"), [][]byte{[]byte("old"), {}})
	if err == nil || err.Error() != "PreviousEncryptionKeys[1] is empty" || ring.primary != nil {
		t.Fatalf("key ring with an empty previous key = %+v, %v", ring, err)
	}
	old, _ := newAEADSealer([]byte("old"))
	sealed, _ := old.seal("refresh-token")
	ring, _ = newAEADKeyRing([]byte("current"), [][]byte{[]byte("old")})
	for in, want := range map[string][3]any{sealed: {"refresh-token", true, true}, "": {"", false, true}, "!!": {"", false, false}, "AAAA": {"", false, false}} {
		if plain, viaPrevious, ok := ring.open(in); [3]any{plain, viaPrevious, ok} != want {
			t.Errorf("open(%q) = %q, %v, %v; want %v", in, plain, viaPrevious, ok, want)
		}
	}
}
