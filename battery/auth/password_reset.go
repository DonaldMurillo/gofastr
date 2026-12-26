package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// PasswordSetter is the UserStore extension that stores a new password hash.
type PasswordSetter interface {
	SetPassword(ctx context.Context, userID, hashedPassword string) error
}

// PasswordSwapper sets newHash only while oldHash is stored, in one statement, and reports whether it wrote.
type PasswordSwapper interface {
	SwapPassword(ctx context.Context, userID, oldHash, newHash string) (bool, error)
}

// PasswordResetConfig configures the plugin.
type PasswordResetConfig struct {
	// BaseURL is the origin of the emailed reset link.
	BaseURL string

	// LinkPath is the same-origin path the reset link opens; default <BasePath>/reset-password.
	LinkPath string

	// TokenTTL is the reset link's lifetime; default one hour.
	TokenTTL time.Duration

	// EmailSender mails the reset link; nil sends nothing.
	EmailSender EmailSender

	// TokenStore keeps reset tokens; nil is an in-memory store, refused in production.
	TokenStore MagicLinkTokenStore

	// BodyTemplate builds the mail body from the reset URL; nil sends the URL alone.
	BodyTemplate func(ctx context.Context, url string) string

	// NoticeTemplate builds the notice a completed reset mails, given the providers it unlinked; nil uses the default text.
	NoticeTemplate func(ctx context.Context, unlinked []string) string

	// DevMode logs hashes of the address and token when EmailSender is nil.
	DevMode bool

	// RateLimit is the per-IP limit on both endpoints; nil means 10 a minute with a 15-minute block.
	RateLimit *RateLimiterConfig
}

// PasswordResetPlugin wires:
type PasswordResetPlugin struct {
	cfg      PasswordResetConfig
	mgr      *AuthManager
	store    MagicLinkTokenStore
	limit    *RateLimiter
	delivery *mailQueue
}

var _ AuthPluginOnStop = (*PasswordResetPlugin)(nil)

// NewPasswordResetPlugin builds the plugin with sensible defaults.
func NewPasswordResetPlugin(cfg PasswordResetConfig) *PasswordResetPlugin {
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = time.Hour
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
	p := &PasswordResetPlugin{
		cfg:      cfg,
		store:    store,
		limit:    newScopedRateLimiter(*cfg.RateLimit, "password_reset"),
		delivery: newMailQueue("password-reset"),
	}
	return p
}

func (p *PasswordResetPlugin) Name() string { return "password-reset" }

func (p *PasswordResetPlugin) Init(mgr *AuthManager) error {
	if why := invalidLinkBaseURL(p.cfg.BaseURL); why != "" {
		return fmt.Errorf("auth: password-reset plugin: BaseURL %q %s", p.cfg.BaseURL, why)
	}
	if p.cfg.LinkPath != "" && (!handler.IsSafeRelativePath(p.cfg.LinkPath) || strings.ContainsAny(p.cfg.LinkPath, "?#")) {
		return fmt.Errorf("auth: password-reset plugin: LinkPath %q is not a same-origin path with no query (one leading \"/\", no scheme or host)", p.cfg.LinkPath)
	}
	if p.cfg.TokenStore == nil {
		if err := refuseInMemoryTokenStore(mgr, "password-reset"); err != nil {
			return err
		}
	}
	p.mgr = mgr
	return nil
}

func (p *PasswordResetPlugin) RegisterRoutes(r *router.Router, basePath string) {
	r = r.Group("", browserAccountOnly)
	r.Post(basePath+"/forgot-password", http.HandlerFunc(p.forgotHandler))
	r.Post(basePath+"/reset-password", http.HandlerFunc(p.resetHandler))
}

func (p *PasswordResetPlugin) burnUnknownBranchWork(r *http.Request) {
	if _, err := createPurposeToken(r.Context(), p.store, purposeReset, "\x00no-account", p.cfg.TokenTTL); err != nil {
		slog.Warn("password-reset decoy token mint failed",
			"plugin", "password-reset", "err", err)
	}
}

func (p *PasswordResetPlugin) forgotHandler(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	if refuseUndecodedMediaType(w, r, true) {
		return
	}
	if !guardAuthLimit(p.limit, w, r) {
		return
	}
	email, ok := p.decodeForgotAddress(w, r)
	if !ok {
		return
	}
	defer p.answerForgot(w, r, isFormRequest(r))
	p.mailResetLink(r, email)
}

// decodeForgotAddress reads and canonicalizes the address, answering a
// malformed body or address itself. ok is false once answered.
func (p *PasswordResetPlugin) decodeForgotAddress(w http.ResponseWriter, r *http.Request) (email string, ok bool) {
	var body struct {
		Email string `json:"email"`
	}
	if isFormRequest(r) {
		v, ok := decodeFormFields(w, r, "email")
		if !ok {
			return "", false
		}
		body.Email = v["email"]
	} else if !decodeJSONLimited(w, r, &body) {
		return "", false
	}
	email, err := p.mgr.canonicalizeEmail(body.Email)
	if err != nil {
		writeAuthErrorFor(w, r, http.StatusBadRequest, err, reasonComposedEmail)
		return "", false
	}
	if !emailWithinLimit(w, r, email) {
		return "", false
	}
	return email, true
}

// answerForgot writes every address the same answer: a form gets the 303, JSON the 200.
func (p *PasswordResetPlugin) answerForgot(w http.ResponseWriter, r *http.Request, isForm bool) {
	if isForm {
		http.Redirect(w, r, successRedirect(w, r, "/"), http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"sent": true})
}

// mailResetLink queues the account's reset link, burning the same work for an address with no account.
func (p *PasswordResetPlugin) mailResetLink(r *http.Request, email string) {
	store := p.mgr.UserStore()
	if store == nil {
		return
	}
	if !p.mgr.allowMailAddress(r.Context(), email) {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "password.reset_requested",
			Email:  email,
			Remote: remoteHost(r),
			Meta:   map[string]string{"throttled": "address"},
		})
		return
	}
	user, _, err := store.FindByEmail(r.Context(), email)
	if err != nil {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "password.reset_requested",
			Email:  email,
			Remote: remoteHost(r),
			Meta:   map[string]string{"known": "false"},
		})
		p.burnUnknownBranchWork(r)
		_, _ = store.FindByID(r.Context(), "no-account")
		return
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "password.reset_requested",
		UserID: user.GetID(),
		Email:  email,
		Remote: remoteHost(r),
		Meta:   map[string]string{"known": "true"},
	})
	tok, err := createPurposeToken(r.Context(), p.store, purposeReset, user.GetID(), p.cfg.TokenTTL)
	if err != nil {
		return
	}
	// The address may have changed since it was read. WithdrawMailedSignIns, called after that, ends the
	// links minted before it; this ends one minted later.
	if now, err := store.FindByID(r.Context(), user.GetID()); err != nil || now == nil || now.GetEmail() != user.GetEmail() {
		if _, err := redeemPurposeToken(r.Context(), p.store, purposeReset, tok); err != nil {
			slog.Warn("password-reset link for a former address could not be ended",
				"plugin", "password-reset", "user_hash", hashedIdentifier(user.GetID()), "err", err)
		}
		return
	}
	p.deliverResetLink(r, user.GetEmail(), tok)
}

// deliverResetLink queues the link, or logs its hashes in DevMode.
func (p *PasswordResetPlugin) deliverResetLink(r *http.Request, to, tok string) {
	linkPath := p.cfg.LinkPath
	if linkPath == "" {
		linkPath = p.mgr.Config().BasePath + "/reset-password"
	}
	resetURL := fmt.Sprintf("%s%s?token=%s", p.cfg.BaseURL, linkPath, tok)
	switch {
	case p.cfg.EmailSender != nil:
		p.queueResetEmail(r.Context(), to, resetURL)
	case p.cfg.DevMode:
		slog.Info("password-reset dev",
			"plugin", "password-reset",
			"email_hash", hashedIdentifier(to),
			"token_hash", hashedIdentifier(tok))
	default:
	}
}

func (p *PasswordResetPlugin) queueResetEmail(requestCtx context.Context, to, resetURL string) {
	p.delivery.enqueue(requestCtx, to, func(ctx context.Context) {
		body := resetURL
		if p.cfg.BodyTemplate != nil {
			body = p.cfg.BodyTemplate(ctx, resetURL)
		}
		if err := p.cfg.EmailSender.Send(ctx, to, body); err != nil {
			slog.Warn("password-reset email send failed",
				"plugin", "password-reset",
				"email_hash", hashedIdentifier(to),
				"err", err)
		}
	})
}

// OnStop stops the mail queue; ctx bounds the wait.
func (p *PasswordResetPlugin) OnStop(ctx context.Context) error {
	return p.delivery.stop(ctx)
}

// dropLinks purges the account's other reset links and reports a store that
// could not drop them.
func (p *PasswordResetPlugin) dropLinks(ctx context.Context, userID, reason, remote string) error {
	n, supported, err := purgePurposeTokens(ctx, p.store, purposeReset, userID)
	switch {
	case err != nil:
		slog.Warn("password-reset sibling token purge failed",
			"plugin", "password-reset", "reason", reason, "user_hash", hashedIdentifier(userID), "err", err)
	case !supported:
		slog.Warn("password-reset could not drop sibling reset tokens: token store does not implement MagicLinkTokenPurger",
			"plugin", "password-reset", "reason", reason, "user_hash", hashedIdentifier(userID))
	case n > 0:
		p.mgr.emitSecurity(ctx, SecurityEvent{
			Kind:   "reset_tokens.purged",
			UserID: userID,
			Remote: remote,
			Meta:   map[string]string{"reason": reason, "count": strconv.Itoa(n)},
		})
	}
	return err
}

func (p *PasswordResetPlugin) resetHandler(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	if refuseUndecodedMediaType(w, r, true) {
		return
	}
	if !guardAuthLimit(p.limit, w, r) {
		return
	}
	body, isForm, ok := p.decodeReset(w, r)
	if !ok {
		return
	}
	userID, ok := p.storeResetPassword(w, r, body, isForm)
	if !ok {
		return
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "password.reset_completed",
		UserID: userID,
		Remote: remoteHost(r),
	})
	unlinked, incomplete := p.evictAfterReset(r, userID)
	if incomplete {
		refuseAuth(w, r, isForm, http.StatusInternalServerError, reasonResetIncomplete)
		return
	}
	if !p.claimAfterReset(w, r, userID, isForm) {
		return
	}

	p.queueResetNotice(r.Context(), userID, unlinked)

	if isForm {
		http.Redirect(w, r, successRedirect(w, r, "/"), http.StatusSeeOther)
		return
	}
	writeAuthJSON(w, r, http.StatusOK, map[string]any{"updated": true}, skipCredentialHeaders)
}

// resetRequest is the JSON a reset posts.
type resetRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// decodeReset reads the link token and the new password, answering 400 for
// a missing one or a password over 128 bytes. ok is false once answered.
func (p *PasswordResetPlugin) decodeReset(w http.ResponseWriter, r *http.Request) (body resetRequest, isForm, ok bool) {
	isForm = isFormRequest(r)
	if isForm {
		v, ok := decodeFormFields(w, r, "token", "password")
		if !ok {
			return body, isForm, false
		}
		body.Token, body.Password = v["token"], v["password"]
	} else if !decodeJSONLimited(w, r, &body) {
		return body, isForm, false
	}
	if body.Token == "" || body.Password == "" {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonTokenAndPasswordRequired)
		return body, isForm, false
	}
	if len(body.Password) > 128 {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonPasswordTooLong)
		return body, isForm, false
	}
	return body, isForm, true
}

// storeResetPassword writes the new password behind the single-use link,
// answering each refusal itself. It names the account; ok is false once answered.
func (p *PasswordResetPlugin) storeResetPassword(w http.ResponseWriter, r *http.Request, body resetRequest, isForm bool) (userID string, ok bool) {
	setter, ok := p.mgr.UserStore().(PasswordSetter)
	if !ok {
		refuseAuth(w, r, isForm, http.StatusInternalServerError, reasonStoreNoPasswordSetter)
		return "", false
	}
	if err := ValidatePasswordStrength(body.Password); err != nil {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonPasswordTooShort)
		return "", false
	}
	hash, err := HashPassword(body.Password)
	if err != nil {
		refuseAuth(w, r, isForm, http.StatusInternalServerError, reasonHashFailed)
		return "", false
	}
	userID, err = redeemPurposeToken(r.Context(), p.store, purposeReset, body.Token)
	if err != nil {
		refuseAuth(w, r, isForm, http.StatusUnauthorized, reasonInvalidToken)
		return "", false
	}
	return userID, p.writeResetPassword(w, r, setter, userID, hash, isForm)
}

// writeResetPassword stores hash for the account, answering 404 or 500 itself.
func (p *PasswordResetPlugin) writeResetPassword(w http.ResponseWriter, r *http.Request, setter PasswordSetter, userID, hash string, isForm bool) bool {
	if err := setter.SetPassword(r.Context(), userID, hash); err != nil {
		if errors.Is(err, ErrUserNotFound) {
			refuseAuth(w, r, isForm, http.StatusNotFound, reasonUserNotFound)
			return false
		}
		refuseAuth(w, r, isForm, http.StatusInternalServerError, reasonSetPasswordFailed)
		return false
	}
	return true
}

// evictAfterReset runs every purge a completed reset owes, each even after
// the last failed. It names the providers it unlinked and whether a step failed.
func (p *PasswordResetPlugin) evictAfterReset(r *http.Request, userID string) (unlinked []string, incomplete bool) {
	incomplete = p.dropLinks(r.Context(), userID, "password_reset", remoteHost(r)) != nil
	if p.purgeResetPasskeys(r, userID) {
		incomplete = true
	}
	var failed bool
	if unlinked, failed = p.unlinkResetOAuth(r, userID); failed {
		incomplete = true
	}
	if p.dropResetSignIns(r, userID) {
		incomplete = true
	}
	return unlinked, incomplete
}

// purgeResetPasskeys removes the account's passkeys, auditing each; it reports a failure. An account that
// must have one keeps them, as it does an authenticator app, or a mailbox alone would open it.
func (p *PasswordResetPlugin) purgeResetPasskeys(r *http.Request, userID string) (failed bool) {
	required, err := p.mgr.passkeyRequired(r.Context(), userID)
	if err != nil {
		slog.Warn("password-reset passkey lookup failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		return true
	}
	if required {
		return false
	}
	n, err := p.mgr.purgeUserPasskeys(r.Context(), userID)
	if err != nil {
		slog.Warn("password-reset passkey removal failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		return true
	}
	if n > 0 {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "passkey.deleted",
			UserID: userID,
			Remote: remoteHost(r),
			Meta:   map[string]string{"reason": "password_reset", "count": strconv.Itoa(n)},
		})
	}
	return false
}

// unlinkResetOAuth removes the account's OAuth identities, auditing each; it reports a failure.
func (p *PasswordResetPlugin) unlinkResetOAuth(r *http.Request, userID string) (unlinked []string, failed bool) {
	lister, unlinker, err := oauthUnlinkTools(p.mgr.UserStore())
	if err == nil {
		unlinked, err = p.mgr.unlinkAllOAuth(r.Context(), userID, lister, unlinker)
	}
	for _, provider := range unlinked {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "oauth.unlinked",
			UserID: userID,
			Remote: remoteHost(r),
			Meta:   map[string]string{"provider": provider, "reason": "password_reset"},
		})
	}
	if err != nil {
		slog.Warn("password-reset OAuth unlink failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		return unlinked, true
	}
	return unlinked, false
}

// dropResetSignIns revokes the account's sessions, mailed sign-ins and API tokens; it reports a failure.
func (p *PasswordResetPlugin) dropResetSignIns(r *http.Request, userID string) (failed bool) {
	if err := p.mgr.revokeUserSessions(r.Context(), userID, "password_reset", remoteHost(r)); err != nil {
		failed = true
	}
	if err := p.mgr.dropMagicLinks(r.Context(), userID, "password_reset", remoteHost(r)); err != nil {
		slog.Warn("password-reset magic-link purge failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		failed = true
	}
	if p.revokeResetAPITokens(r, userID) {
		failed = true
	}
	return failed
}

// revokeResetAPITokens revokes the account's API tokens, auditing the removal; it reports a failure.
func (p *PasswordResetPlugin) revokeResetAPITokens(r *http.Request, userID string) (failed bool) {
	n, supported, err := p.mgr.revokeUserAPITokens(r.Context(), userID)
	if err != nil {
		slog.Warn("password-reset API token revocation failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		return true
	}
	if supported && n > 0 {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "token.revoked",
			UserID: userID,
			Remote: remoteHost(r),
			Meta:   map[string]string{"reason": "password_reset", "count": strconv.Itoa(n)},
		})
	}
	return false
}

// claimAfterReset marks an unverified account claimed, answering 500 itself; it reports whether to go on.
func (p *PasswordResetPlugin) claimAfterReset(w http.ResponseWriter, r *http.Request, userID string, isForm bool) bool {
	checker, ok := p.mgr.UserStore().(EmailVerifiedChecker)
	if !ok {
		return true
	}
	verified, err := checker.IsEmailVerified(r.Context(), userID)
	if err == nil && !verified {
		err = p.mgr.claimAccount(r.Context(), userID, "password_reset", remoteHost(r), false)
	}
	if err != nil {
		slog.Warn("password-reset account claim failed",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		refuseAuth(w, r, isForm, http.StatusInternalServerError, reasonResetIncomplete)
		return false
	}
	return true
}

func (p *PasswordResetPlugin) queueResetNotice(requestCtx context.Context, userID string, unlinked []string) {
	if p.cfg.EmailSender == nil {
		return
	}
	user, err := p.mgr.UserStore().FindByID(requestCtx, userID)
	if err != nil || user == nil || user.GetEmail() == "" {
		slog.Warn("password-reset notice skipped: no address for the account",
			"plugin", "password-reset", "user_hash", hashedIdentifier(userID), "err", err)
		return
	}
	to := user.GetEmail()
	p.delivery.enqueue(requestCtx, to, func(ctx context.Context) {
		var body string
		if p.cfg.NoticeTemplate != nil {
			body = p.cfg.NoticeTemplate(ctx, unlinked)
		} else {
			body = defaultResetNotice(ctx, unlinked)
		}
		if err := p.cfg.EmailSender.Send(ctx, to, body); err != nil {
			slog.Warn("password-reset notice send failed",
				"plugin", "password-reset", "email_hash", hashedIdentifier(to), "err", err)
		}
	})
}

func defaultResetNotice(ctx context.Context, unlinked []string) string {
	parts := []string{resetNoticeDone.Text(ctx)}
	if len(unlinked) > 0 {
		parts = append(parts, resetNoticeUnlinked.Text(ctx, map[string]any{"providers": strings.Join(unlinked, ", ")}))
	}
	parts = append(parts, resetNoticeWarning.Text(ctx))
	return strings.Join(parts, "\n\n")
}
