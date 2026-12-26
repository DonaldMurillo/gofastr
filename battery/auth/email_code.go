package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
)

// EmailCodeSender mails a one-time sign-in code to an address.
type EmailCodeSender interface {
	SendSignInCode(ctx context.Context, email, code string) error
}

// EmailCodeConfig configures the EmailCodePlugin.
type EmailCodeConfig struct {
	// CodeTTL is how long a code stays valid (default: 10 minutes).
	CodeTTL time.Duration

	// EmailSender mails the code. Required unless DevMode is set.
	EmailSender EmailCodeSender

	// TokenStore persists pending challenges and must implement
	// MagicLinkTokenPeeker. Defaults to an in-memory store.
	TokenStore MagicLinkTokenStore

	// OnSuccessURL is where a form sign-in is redirected, and the
	// "redirect" a JSON one is told (default: "/").
	OnSuccessURL string

	// TwoFactorURL is where a sign-in of a 2FA account goes, a
	// same-origin path. Required next to a 2FA plugin.
	TwoFactorURL string

	// OnFailureURL is the same-origin page a refused code goes back to, with ?error= and next; empty uses the Referer.
	OnFailureURL string

	// RateLimit is the per-IP limit on /email-code/send (default: 10 a
	// minute, 15-minute block).
	RateLimit *RateLimiterConfig

	// VerifyRateLimit is the per-IP limit on /email-code/verify
	// (default: 30 a minute, 5-minute block).
	VerifyRateLimit *RateLimiterConfig

	// AddressGuessLimit caps code guesses per address across all its
	// challenges (default: 10 an hour, 1-hour block).
	AddressGuessLimit *RateLimiterConfig

	// DevMode lets send run without an EmailSender, logging hashes only.
	DevMode bool
}

func (c *EmailCodeConfig) defaults() {
	if c.CodeTTL <= 0 {
		c.CodeTTL = 10 * time.Minute
	}
	if c.OnSuccessURL == "" {
		c.OnSuccessURL = "/"
	}
	if c.RateLimit == nil {
		c.RateLimit = &RateLimiterConfig{MaxAttempts: 10, Window: time.Minute, BlockDuration: 15 * time.Minute}
	}
	if c.VerifyRateLimit == nil {
		c.VerifyRateLimit = &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, BlockDuration: 5 * time.Minute}
	}
	if c.AddressGuessLimit == nil {
		c.AddressGuessLimit = &RateLimiterConfig{MaxAttempts: 10, Window: time.Hour, BlockDuration: time.Hour}
	}
}

const (
	emailCodeDigits           = 8
	emailCodeChallengeGuesses = 5
)

const (
	emailCodeCookie    = "__Host-gofastr_email_code"
	emailCodeCookieDev = "gofastr_email_code"
)

// EmailCodePlugin signs a user in with a one-time code mailed to their
// address and typed into the browser that asked for it.
type EmailCodePlugin struct {
	config      EmailCodeConfig
	mgr         *AuthManager
	tokenStore  MagicLinkTokenStore
	peeker      MagicLinkTokenPeeker
	codeKey     []byte
	sendLimit   *RateLimiter
	verifyLimit *RateLimiter
	challenge   *RateLimiter
	address     *RateLimiter
	delivery    *mailQueue // used with AuthConfig.InviteOnly
}

var _ AuthPluginOnStop = (*EmailCodePlugin)(nil)

// NewEmailCodePlugin creates the emailed-code sign-in plugin.
func NewEmailCodePlugin(config EmailCodeConfig) *EmailCodePlugin {
	config.defaults()
	store := config.TokenStore
	if store == nil {
		store = NewMemoryMagicLinkTokenStore()
	}
	return &EmailCodePlugin{
		config:      config,
		tokenStore:  store,
		sendLimit:   newScopedRateLimiter(*config.RateLimit, "emailcode_send"),
		verifyLimit: newScopedRateLimiter(*config.VerifyRateLimit, "emailcode_verify"),
		challenge: newScopedRateLimiter(RateLimiterConfig{
			MaxAttempts: emailCodeChallengeGuesses, Window: config.CodeTTL, BlockDuration: config.CodeTTL,
			Store: config.VerifyRateLimit.Store,
		}, "emailcode_challenge"),
		address:  newScopedRateLimiter(*config.AddressGuessLimit, "emailcode_address"),
		delivery: newMailQueue("email-code"),
	}
}

// Name returns the plugin identifier.
func (p *EmailCodePlugin) Name() string { return "email-code" }

// OnStop stops the mail queue; ctx bounds the wait.
func (p *EmailCodePlugin) OnStop(ctx context.Context) error {
	return p.delivery.stop(ctx)
}

// Init checks the store and the two-factor page and derives the code key.
func (p *EmailCodePlugin) Init(mgr *AuthManager) error {
	peeker, ok := p.tokenStore.(MagicLinkTokenPeeker)
	if !ok {
		return errors.New("auth: email-code plugin: TokenStore must implement MagicLinkTokenPeeker: verify reads a challenge's address to meter guesses before anything is consumed")
	}
	if p.config.TokenStore == nil {
		if err := refuseInMemoryTokenStore(mgr, "email-code"); err != nil {
			return err
		}
	}
	if to := p.config.OnFailureURL; to != "" && !handler.IsSafeRelativePath(to) {
		return fmt.Errorf("auth: email-code plugin: EmailCodeConfig.OnFailureURL %q is not a same-origin path (one leading \"/\", no scheme or host)", to)
	}
	if err := checkTwoFactorURL("email-code", "EmailCodeConfig.TwoFactorURL", p.config.TwoFactorURL); err != nil {
		return err
	}
	if err := requireTwoFactorURL(mgr, "email-code", "EmailCodeConfig.TwoFactorURL", p.config.TwoFactorURL, "an emailed-code sign-in", "OnSuccessURL"); err != nil {
		return err
	}
	secret := mgr.Config().JWTSecret
	if secret == "" {
		return errors.New("auth: email-code plugin: AuthConfig.JWTSecret is empty: the code is derived from it so every replica can check it")
	}
	p.codeKey = flowKey(secret, "email-code")
	p.peeker = peeker
	p.mgr = mgr
	return nil
}

// RegisterRoutes mounts send and verify.
func (p *EmailCodePlugin) RegisterRoutes(r *router.Router, basePath string) {
	r = r.Group("", browserAccountOnly)
	r.Post(basePath+"/email-code/send", http.HandlerFunc(p.sendHandler))
	r.Post(basePath+"/email-code/verify", http.HandlerFunc(p.verifyHandler))
}

func (p *EmailCodePlugin) codeFor(token string) string {
	mac := hmac.New(sha256.New, p.codeKey)
	mac.Write([]byte(token))
	n := binary.BigEndian.Uint64(mac.Sum(nil)[:8]) % 100_000_000
	return fmt.Sprintf("%0*d", emailCodeDigits, n)
}

func (p *EmailCodePlugin) cookieName() string {
	if p.mgr.Config().SessionSecure {
		return emailCodeCookie
	}
	return emailCodeCookieDev
}

func (p *EmailCodePlugin) setChallengeCookie(w http.ResponseWriter, token string) {
	c := &http.Cookie{
		Name:     p.cookieName(),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   p.mgr.Config().SessionSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(p.config.CodeTTL / time.Second),
	}
	if token == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0)
	}
	http.SetCookie(w, c)
}

func readField(w http.ResponseWriter, r *http.Request, isForm bool, name string) (string, bool) {
	if isForm {
		r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
		if !parseAuthFormOrRefuse(w, r) {
			return "", false
		}
		return r.PostFormValue(name), true
	}
	var body struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if !decodeJSONLimited(w, r, &body) {
		return "", false
	}
	if name == "code" {
		return body.Code, true
	}
	return body.Email, true
}

func (p *EmailCodePlugin) sendHandler(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	if refuseUndecodedMediaType(w, r, true) {
		return
	}
	if !guardAuthLimit(p.sendLimit, w, r) {
		return
	}
	isForm := isFormRequest(r)
	raw, ok := readField(w, r, isForm, "email")
	if !ok {
		return
	}
	email, err := p.mgr.canonicalizeEmail(raw)
	if err != nil {
		writeAuthErrorFor(w, r, http.StatusBadRequest, err, reasonComposedEmail)
		return
	}
	if email == "" {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonEmailIsRequired)
		return
	}
	if !emailWithinLimit(w, r, email) {
		return
	}

	requested := p.requestedEvent(r.Context(), email, remoteHost(r))
	if !p.mgr.allowMailAddress(r.Context(), email) {
		p.sendInCooldown(w, r, requested, email)
		return
	}

	if p.config.EmailSender == nil && !p.config.DevMode {
		writeAuthError(w, r, http.StatusServiceUnavailable, reasonEmailCodeDeliveryNotConfigured)
		return
	}
	token, ok := p.newChallenge(w, r, email)
	if !ok {
		return
	}
	if !p.mailCode(w, r, email, token) {
		return
	}
	p.mgr.emitSecurity(r.Context(), requested)
	p.setChallengeCookie(w, token)
	p.writeSent(w, r)
}

// requestedEvent is the audit event of a send for email, naming the account when the address has one.
func (p *EmailCodePlugin) requestedEvent(ctx context.Context, email, remote string) SecurityEvent {
	requested := SecurityEvent{Kind: "emailcode.requested", Email: email, Remote: remote}
	if store := p.mgr.UserStore(); store != nil {
		if u, _, err := store.FindByEmail(ctx, email); err == nil && u != nil {
			requested.UserID = u.GetID()
		}
	}
	return requested
}

// sendInCooldown answers a send inside the per-address mail cooldown: the
// browser keeps a live challenge for the address, or gets a new challenge
// whose code is mailed to no one.
func (p *EmailCodePlugin) sendInCooldown(w http.ResponseWriter, r *http.Request, requested SecurityEvent, email string) {
	requested.Meta = map[string]string{"throttled": "address"}
	p.mgr.emitSecurity(r.Context(), requested)
	live, err := p.holdsLiveChallenge(r, email)
	if err != nil {
		slog.Warn("auth: email-code challenge lookup failed: keeping the browser's challenge", "err", err)
		writeAuthError(w, r, http.StatusServiceUnavailable, reasonTryAgainShortly)
		return
	}
	if live {
		p.writeSent(w, r)
		return
	}
	token, ok := p.newChallenge(w, r, email)
	if !ok {
		return
	}
	p.setChallengeCookie(w, token)
	p.writeSent(w, r)
}

// newChallenge stores a challenge for email and answers 500 when the store cannot take it.
func (p *EmailCodePlugin) newChallenge(w http.ResponseWriter, r *http.Request, email string) (string, bool) {
	token, err := createPurposeToken(r.Context(), p.tokenStore, purposeEmailCode, email, p.config.CodeTTL)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonFailedToCreateToken)
		return "", false
	}
	return token, true
}

// mailCode mails the code derived from token to email, or logs its hashes in DevMode, and reports whether it went out.
func (p *EmailCodePlugin) mailCode(w http.ResponseWriter, r *http.Request, email, token string) bool {
	code := p.codeFor(token)
	if p.config.EmailSender == nil {
		slog.Info("email-code dev",
			"plugin", "email-code",
			"email_hash", hashedIdentifier(email),
			"code_hash", hashedIdentifier(code))
		return true
	}
	if p.mgr.Config().InviteOnly {
		return p.mgr.mailInvited(w, r, p.delivery, email, func(ctx context.Context) error {
			return p.config.EmailSender.SendSignInCode(ctx, email, code)
		})
	}
	if err := p.config.EmailSender.SendSignInCode(r.Context(), email, code); err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonFailedToSendEmail)
		return false
	}
	return true
}

func (p *EmailCodePlugin) holdsLiveChallenge(r *http.Request, email string) (bool, error) {
	c, err := r.Cookie(p.cookieName())
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return false, nil
	}
	raw, err := p.peeker.PeekToken(r.Context(), c.Value)
	if errors.Is(err, ErrTokenNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	addr, ok := peekPurposePayload(raw, purposeEmailCode)
	return ok && addr == email, nil
}

func (p *EmailCodePlugin) writeSent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isFormRequest(r) {
		target := successRedirect(w, r, "")
		if target == "" {
			target = safeReferer(r)
		}
		if target == "" {
			target = "/"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	writeAuthJSON(w, r, http.StatusOK, map[string]any{
		"message": reasonEmailCodeSent.Text(r.Context()),
		"success": true,
	})
}

func normalizeCode(s string) string {
	return strings.Map(func(c rune) rune {
		if c == ' ' || c == '-' {
			return -1
		}
		return c
	}, s)
}

func (p *EmailCodePlugin) verifyHandler(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	if refuseUndecodedMediaType(w, r, true) {
		return
	}
	isForm := isFormRequest(r)
	if allowed, retry := p.verifyLimit.AllowContext(r.Context(), p.verifyLimit.clientIP(r)); !allowed {
		w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
		if isForm {
			// The refusal keeps the form's next; a body that does not parse has none.
			r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
			_ = parseAuthForm(r)
		}
		p.refuse(w, r, isForm, http.StatusTooManyRequests, reasonRateLimit)
		return
	}
	raw, ok := readField(w, r, isForm, "code")
	if !ok {
		return
	}
	code := normalizeCode(raw)
	if code == "" {
		p.refuse(w, r, isForm, http.StatusBadRequest, reasonCodeRequired)
		return
	}
	token, ok := p.challengeToken(r)
	if !ok {
		p.refuse(w, r, isForm, http.StatusUnauthorized, reasonInvalidCode)
		return
	}
	email, ok := p.challengeAddress(r, token)
	if !ok {
		p.refuse(w, r, isForm, http.StatusUnauthorized, reasonInvalidCode)
		return
	}

	if !p.spendGuess(w, r, p.address, "address:"+sha256hex(email), "", email) {
		return
	}
	if !p.spendGuess(w, r, p.challenge, "challenge:"+sha256hex(token), token, email) {
		return
	}
	if !p.codeMatches(code, token) {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{Kind: "emailcode.failed", Email: email, Remote: remoteHost(r)})
		p.refuse(w, r, isForm, http.StatusUnauthorized, reasonInvalidCode)
		return
	}
	p.finishSignIn(w, r, isForm, email, token)
}

// challengeToken is the challenge cookie the browser holds, within the length the route reads.
func (p *EmailCodePlugin) challengeToken(r *http.Request) (string, bool) {
	c, err := r.Cookie(p.cookieName())
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return "", false
	}
	return c.Value, true
}

// SentTo is the address the browser making r last asked a code for, for the
// page that takes the code. It is "" once the challenge is used or expired.
func (p *EmailCodePlugin) SentTo(r *http.Request) string {
	token, ok := p.challengeToken(r)
	if !ok {
		return ""
	}
	email, ok := p.challengeAddress(r, token)
	if !ok {
		return ""
	}
	return email
}

// challengeAddress is the address the browser's challenge was minted for.
func (p *EmailCodePlugin) challengeAddress(r *http.Request, token string) (string, bool) {
	stored, err := p.peeker.PeekToken(r.Context(), token)
	if err != nil {
		return "", false
	}
	email, ok := peekPurposePayload(stored, purposeEmailCode)
	return email, ok
}

// codeMatches reports whether code is the one derived from the challenge token.
func (p *EmailCodePlugin) codeMatches(code, token string) bool {
	want := p.codeFor(token)
	return len(code) == len(want) && subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1
}

// finishSignIn redeems the proved challenge and answers with the session it mints for the address.
func (p *EmailCodePlugin) finishSignIn(w http.ResponseWriter, r *http.Request, isForm bool, email, token string) {
	proof, refused := p.mgr.redeemMailbox(r.Context(), p.tokenStore, purposeEmailCode, token)
	if refused != nil {
		reason := refused.reason
		if refused.stale {
			reason = reasonInvalidCode
		}
		p.refuse(w, r, isForm, refused.status(), reason)
		return
	}
	p.setChallengeCookie(w, "")

	user, sess, pending, refused := p.mgr.signInMailboxOwner(r.Context(), r, proof, "email_code")
	if refused != nil {
		p.refuse(w, r, isForm, refused.status(), refused.reason)
		return
	}
	mintSessionCookie(w, p.mgr.Config(), sess.Token, sess.ExpiresAt)
	consumed := SecurityEvent{Kind: "emailcode.consumed", UserID: user.GetID(), Email: email, Remote: remoteHost(r)}
	if pending {
		consumed.Meta = map[string]string{"two_factor": "pending"}
	}
	p.mgr.emitSecurity(r.Context(), consumed)

	target := p.config.OnSuccessURL
	if isForm {
		target = successRedirect(w, r, target)
	}
	if pending {
		target = heldAt(p.config.TwoFactorURL, formNext(r))
	}
	target = safeRedirectURL(target)
	if isForm {
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	out := map[string]any{"redirect": target, "success": true}
	if pending {
		out["two_factor_required"] = true
	}
	writeAuthJSON(w, r, http.StatusOK, out)
}

func (p *EmailCodePlugin) refuse(w http.ResponseWriter, r *http.Request, isForm bool, status int, reason i18n.Phrase) {
	if isForm && p.config.OnFailureURL != "" {
		redirectAuthError(w, r, p.config.OnFailureURL, reason, formNext(r))
		return
	}
	if isForm {
		writeLoginFormError(w, r, status, reason)
		return
	}
	writeAuthError(w, r, status, reason)
}

func (p *EmailCodePlugin) spendGuess(w http.ResponseWriter, r *http.Request, rl *RateLimiter, key, token, email string) bool {
	allowed, retry, err := rl.Admit(r.Context(), key)
	if err != nil {
		slog.Warn("auth: email-code guess budget store error: failing closed", "err", err)
		w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
		writeAuthError(w, r, http.StatusServiceUnavailable, reasonTryAgainShortly)
		return false
	}
	if allowed {
		return true
	}
	if token != "" {
		if _, err := redeemPurposeToken(r.Context(), p.tokenStore, purposeEmailCode, token); err != nil && !errors.Is(err, ErrTokenNotFound) {
			slog.Warn("auth: dropping a spent email-code challenge failed", "err", err)
		}
		p.setChallengeCookie(w, "")
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{Kind: "emailcode.locked", Email: email, Remote: remoteHost(r)})
	w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
	p.refuse(w, r, isFormRequest(r), http.StatusTooManyRequests, reasonCodeAttemptsSpent)
	return false
}
