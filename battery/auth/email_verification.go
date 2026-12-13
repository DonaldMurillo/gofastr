package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// EmailSender sends one transactional mail.
type EmailSender interface {
	Send(ctx context.Context, to, body string) error
}

// EmailVerifier marks a user's address verified.
type EmailVerifier interface {
	MarkEmailVerified(ctx context.Context, userID string) error
}

// EmailVerificationConfig configures the plugin.
type EmailVerificationConfig struct {
	// BaseURL is the application URL used to construct the verification link.
	BaseURL string
	// TokenTTL is the verification link's lifetime. Default 24h.
	TokenTTL time.Duration
	// EmailSender mails the link; nil answers 503 unless DevMode is set.
	EmailSender EmailSender
	// BodyTemplate builds the mail body from the link; nil sends the link alone.
	BodyTemplate func(ctx context.Context, url string) string
	// TokenStore keeps verification tokens; nil is an in-memory store, refused in production.
	TokenStore MagicLinkTokenStore
	// DevMode logs hashes of the address and token when EmailSender is nil.
	DevMode bool
	// RateLimit is the per-IP limit on send-verification; nil means 10 a minute with a 15-minute block.
	RateLimit *RateLimiterConfig
	// VerifyRateLimit is the per-IP limit on verify-email; nil means 30 a minute with a 5-minute block.
	VerifyRateLimit *RateLimiterConfig
}

// EmailVerificationPlugin wires:
type EmailVerificationPlugin struct {
	cfg         EmailVerificationConfig
	mgr         *AuthManager
	store       MagicLinkTokenStore // reusing the magic-link token shape
	limit       *RateLimiter
	verifyLimit *RateLimiter
	tagKey      []byte
}

// NewEmailVerificationPlugin builds the plugin with sensible defaults.
func NewEmailVerificationPlugin(cfg EmailVerificationConfig) *EmailVerificationPlugin {
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = 24 * time.Hour
	}
	store := cfg.TokenStore
	if store == nil {
		store = NewMemoryMagicLinkTokenStore()
	}
	if cfg.RateLimit == nil {
		cfg.RateLimit = &RateLimiterConfig{
			MaxAttempts:   10,
			Window:        time.Minute,
			BlockDuration: 15 * time.Minute,
		}
	}
	if cfg.VerifyRateLimit == nil {
		cfg.VerifyRateLimit = &RateLimiterConfig{
			MaxAttempts:   30,
			Window:        time.Minute,
			BlockDuration: 5 * time.Minute,
		}
	}
	p := &EmailVerificationPlugin{
		cfg:         cfg,
		store:       store,
		limit:       newScopedRateLimiter(*cfg.RateLimit, "email_verification"),
		verifyLimit: newScopedRateLimiter(*cfg.VerifyRateLimit, "email_verification_verify"),
	}
	return p
}

func (p *EmailVerificationPlugin) Name() string { return "email-verification" }

func (p *EmailVerificationPlugin) Init(mgr *AuthManager) error {
	if why := invalidLinkBaseURL(p.cfg.BaseURL); why != "" {
		return fmt.Errorf("auth: email-verification plugin: BaseURL %q %s", p.cfg.BaseURL, why)
	}
	if p.cfg.TokenStore == nil {
		if err := refuseInMemoryTokenStore(mgr, "email-verification"); err != nil {
			return err
		}
	}
	p.tagKey = flowKey(mgr.Config().JWTSecret, "email-verification")
	p.mgr = mgr
	return nil
}

func (p *EmailVerificationPlugin) RegisterRoutes(r *router.Router, basePath string) {
	r = r.Group("", browserAccountOnly)
	r.Post(basePath+"/send-verification", http.HandlerFunc(p.sendHandler))
	r.Get(basePath+"/verify-email", http.HandlerFunc(p.verifyHandler))
}

func (p *EmailVerificationPlugin) sendVerificationUser(w http.ResponseWriter, r *http.Request) (User, bool) {
	if rejectDelegatedCaller(w, r) {
		return nil, false
	}
	sess, err := p.mgr.requestSession(r, false)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, reasonNoSession)
		return nil, false
	}
	if sess.PendingTwoFactor {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return nil, false
	}
	store := p.mgr.UserStore()
	if store == nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserStoreNotConfigured)
		return nil, false
	}
	user, err := store.FindByID(r.Context(), sess.UserID)
	if errors.Is(err, ErrUserNotFound) || (err == nil && user == nil) {
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidSession)
		return nil, false
	}
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
		return nil, false
	}
	return user, true
}

func (p *EmailVerificationPlugin) sendHandler(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	user, ok := p.sendVerificationUser(w, r)
	if !ok {
		return
	}
	if p.limit != nil && !p.limit.guard(w, r) {
		return
	}
	tok, err := createPurposeToken(r.Context(), p.store, purposeVerify, user.GetID(), p.cfg.TokenTTL)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonTokenCreateFailed)
		return
	}

	verifyURL := fmt.Sprintf("%s%s/verify-email?token=%s",
		p.cfg.BaseURL, p.mgr.Config().BasePath, p.linkToken(tok, p.boundAddress(user)))

	switch {
	case p.cfg.EmailSender != nil:
		emailBody := verifyURL
		if p.cfg.BodyTemplate != nil {
			emailBody = p.cfg.BodyTemplate(r.Context(), verifyURL)
		}
		if err := p.cfg.EmailSender.Send(r.Context(), user.GetEmail(), emailBody); err != nil {
			writeAuthError(w, r, http.StatusInternalServerError, reasonEmailSendFailed)
			return
		}
	case p.cfg.DevMode:
		slog.Info("email-verification dev",
			"plugin", "email-verification",
			"email_hash", hashedIdentifier(user.GetEmail()),
			"token_hash", hashedIdentifier(tok))
	default:
		writeAuthError(w, r, http.StatusServiceUnavailable, reasonEmailDeliveryNotConfigured)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"sent": true})
}

// linkToken is tok with the tag binding it to the address its link is
// mailed to.
func (p *EmailVerificationPlugin) linkToken(tok, address string) string {
	return tok + "." + p.linkTag(tok, address)
}

// linkTag is the keyed tag of tok and address under the manager's secret.
func (p *EmailVerificationPlugin) linkTag(tok, address string) string {
	mac := hmac.New(sha256.New, p.tagKey)
	mac.Write([]byte(tok))
	mac.Write([]byte{0})
	mac.Write([]byte(address))
	return hex.EncodeToString(mac.Sum(nil))
}

// boundAddress is user's address under the manager's canonical rule.
func (p *EmailVerificationPlugin) boundAddress(user User) string {
	return canonicalEmailOrEmpty(p.mgr.canonicalizeEmail)(user.GetEmail())
}

func (p *EmailVerificationPlugin) verifyHandler(w http.ResponseWriter, r *http.Request) {
	param := r.URL.Query().Get("token")
	if param == "" {
		writeAuthError(w, r, http.StatusBadRequest, reasonTokenRequired)
		return
	}
	verifier, ok := p.mgr.UserStore().(EmailVerifier)
	if !ok {
		writeAuthError(w, r, http.StatusInternalServerError, reasonStoreNoEmailVerifier)
		return
	}
	sess := p.fullSession(w, r)
	if sess == nil {
		return
	}
	if p.verifyLimit != nil && !p.verifyLimit.guard(w, r) {
		return
	}
	tok, ok := p.linkFor(w, r, sess, param)
	if !ok {
		return
	}
	userID, err := redeemPurposeToken(r.Context(), p.store, purposeVerify, tok)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidToken)
		return
	}
	if userID != sess.UserID {
		writeAuthError(w, r, http.StatusForbidden, reasonVerifyOtherAccount)
		return
	}
	if err := verifier.MarkEmailVerified(r.Context(), userID); err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonMarkVerifiedFailed)
		return
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "email.verified",
		UserID: userID,
		Remote: remoteHost(r),
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"verified": true})
}

// fullSession is the request's session once it is past the second factor,
// or nil after the refusal: a request without a session gets the same-site
// hop page or the sign-in refusal, a pending one the second-factor refusal.
func (p *EmailVerificationPlugin) fullSession(w http.ResponseWriter, r *http.Request) *Session {
	if rejectDelegatedCaller(w, r) {
		return nil
	}
	sess, err := p.mgr.requestSession(r, false)
	if err != nil {
		p.refuseWithoutSession(w, r)
		return nil
	}
	if !p.mgr.requireSessionUser(w, r, sess.UserID) {
		return nil
	}
	if sess.PendingTwoFactor {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return nil
	}
	return sess
}

// refuseWithoutSession answers a request that carries no session: the
// same-site hop page when the link can reload itself, else the sign-in refusal.
func (p *EmailVerificationPlugin) refuseWithoutSession(w http.ResponseWriter, r *http.Request) {
	if !handler.NeedsSameSiteHop(r) {
		writeAuthError(w, r, http.StatusUnauthorized, reasonVerifySignIn)
		return
	}
	if target, ok := sameOriginTarget(r); ok {
		writeSameSiteHop(w, r, p.mgr.config.Pages, handler.SameSiteHopTarget(r, target), verifyHopTitle)
		return
	}
	writeAuthError(w, r, http.StatusUnauthorized, reasonVerifySignIn)
}

// linkFor answers the store token of a link the session user may redeem:
// one that carries its tag, was minted for that user and is tagged for
// the user's current address. Anything else is refused here. A link
// minted for another account stays redeemable for its owner.
func (p *EmailVerificationPlugin) linkFor(w http.ResponseWriter, r *http.Request, sess *Session, param string) (string, bool) {
	tok, tag, tagged := strings.CutLast(param, ".")
	if !tagged {
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidToken)
		return "", false
	}
	if peeker, ok := p.store.(MagicLinkTokenPeeker); ok {
		raw, err := peeker.PeekToken(r.Context(), tok)
		if err != nil {
			writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidToken)
			return "", false
		}
		if owner, ok := peekPurposePayload(raw, purposeVerify); ok && owner != sess.UserID {
			writeAuthError(w, r, http.StatusForbidden, reasonVerifyOtherAccount)
			return "", false
		}
	}
	user, err := p.mgr.UserStore().FindByID(r.Context(), sess.UserID)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(tag), []byte(p.linkTag(tok, p.boundAddress(user)))) != 1 {
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidToken)
		return "", false
	}
	return tok, true
}
