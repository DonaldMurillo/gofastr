package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

func (c *CorePlugin) changePasswordHandler() http.HandlerFunc { return c.servePasswordChange }

// servePasswordChange swaps the password behind a verified current one,
// then signs every other session and mailed sign-in out.
func (c *CorePlugin) servePasswordChange(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) {
		return
	}
	sess, ok := c.changePasswordSession(w, r)
	if !ok {
		return
	}
	if refuseUndecodedMediaType(w, r, false) {
		return
	}
	if !guardAuthLimit(c.loginLimit, w, r) {
		return
	}
	body, ok := decodePasswordChange(w, r)
	if !ok {
		return
	}
	store := c.mgr.UserStore()
	setter, ok := store.(PasswordSetter)
	if !ok {
		writeAuthError(w, r, http.StatusInternalServerError, reasonStoreNoPasswordSetter)
		return
	}
	user, hash, ok := c.currentPasswordHash(w, r, store, sess, body)
	if !ok {
		return
	}
	newHash, err := HashPassword(body.Password)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonHashFailed)
		return
	}
	if !c.swapCheckedPassword(w, r, store, setter, sess, user, hash, newHash) {
		return
	}
	c.mgr.emitSecurity(r.Context(), SecurityEvent{Kind: "password.changed", UserID: sess.UserID, Remote: remoteHost(r)})
	if !c.purgeAfterChange(w, r, sess) {
		return
	}
	c.finishPasswordChange(w, r, sess, user.GetEmail(), newHash)
}

// changePasswordSession is the interactive session a password change
// needs: no API-token or embed caller, no pending second factor, and the
// second factor proven when the account has one. ok is false once answered.
func (c *CorePlugin) changePasswordSession(w http.ResponseWriter, r *http.Request) (sess *Session, ok bool) {
	ctx := r.Context()
	if _, tokenAuth := TokenScopes(ctx); tokenAuth {
		writeAuthError(w, r, http.StatusUnauthorized, reasonPasswordChangeToken)
		return nil, false
	}
	if _, embedded := embed.GrantFromContext(ctx); embedded {
		writeAuthError(w, r, http.StatusUnauthorized, reasonPasswordChangeEmbed)
		return nil, false
	}
	sess, err := c.mgr.requestSession(r, false)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
		return nil, false
	}
	if !c.mgr.requireSessionUser(w, r, sess.UserID) {
		return nil, false
	}
	if sess.PendingTwoFactor {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return nil, false
	}
	twoFA, err := c.mgr.TwoFactorEnabled(ctx, sess.UserID)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonTwoFactorStateLookupFailed)
		return nil, false
	}
	if twoFA && !sess.TwoFactorVerified {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return nil, false
	}
	return sess, true
}

// passwordChangeBody is the JSON a password change posts.
type passwordChangeBody struct {
	Current  string  `json:"current_password"`
	Password string  `json:"password"`
	Confirm  *string `json:"confirm_password"`
}

// decodePasswordChange reads the body and answers 422 for a missing
// password, one over 128 bytes, a too short one or an unconfirmed one.
// ok is false once answered.
func decodePasswordChange(w http.ResponseWriter, r *http.Request) (body passwordChangeBody, ok bool) {
	if !decodeJSONLimited(w, r, &body) {
		return body, false
	}
	switch {
	case body.Current == "":
		writeAuthFieldError(w, r, reasonCurrentPasswordRequired, "current_password", schema.Violation{Reason: schema.ReasonRequired})
	case body.Password == "":
		writeAuthFieldError(w, r, reasonNewPasswordRequired, "password", schema.Violation{Reason: schema.ReasonRequired})
	case len(body.Password) > 128:
		writeAuthFieldError(w, r, reasonPasswordTooLong, "password", schema.Violation{Reason: schema.ReasonMaxLength, Params: map[string]any{"max": 128}})
	case ValidatePasswordStrength(body.Password) != nil:
		writeAuthFieldError(w, r, reasonPasswordTooShortField, "password", schema.Violation{Reason: schema.ReasonMinLength, Params: map[string]any{"min": RecommendedMinPasswordBytes}})
	case body.Confirm != nil && *body.Confirm != body.Password:
		writeAuthFieldError(w, r, reasonPasswordsMismatch, "confirm_password", schema.Violation{Reason: reasonConfirmMismatch})
	default:
		return body, true
	}
	return body, false
}

// accountKey is the address the per-account login budget is keyed on: the
// canonical one, or the stored one when it does not canonicalize.
func (c *CorePlugin) accountKey(user User) string {
	email, err := c.mgr.canonicalizeEmail(user.GetEmail())
	if err != nil {
		return user.GetEmail()
	}
	return email
}

// currentPasswordHash checks body.Current against the account's stored
// hash once the per-account login budget admits the guess. It answers 401,
// 429 or 422 itself; ok is false once answered.
func (c *CorePlugin) currentPasswordHash(w http.ResponseWriter, r *http.Request, store UserStore, sess *Session, body passwordChangeBody) (user User, hash string, ok bool) {
	ctx := r.Context()
	user, err := store.FindByID(ctx, sess.UserID)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
		return nil, "", false
	}
	if !guardAccountLimit(c.loginLimitAccount, w, r, "account:"+c.accountKey(user)) {
		return nil, "", false
	}
	_, hash, err = store.FindByEmail(ctx, user.GetEmail())
	if err != nil || !verifyPassword(body.Current, hash) {
		c.mgr.emitSecurity(ctx, SecurityEvent{
			Kind: "password.change_failed", UserID: sess.UserID, Remote: remoteHost(r),
			Meta: map[string]string{"reason": "bad_credentials"},
		})
		writeAuthFieldError(w, r, reasonCurrentPasswordIncorrect, "current_password", schema.Violation{Reason: reasonCurrentMismatch})
		return nil, "", false
	}
	if body.Password == body.Current {
		writeAuthFieldError(w, r, reasonPasswordUnchanged, "password", schema.Violation{Reason: reasonMustDiffer})
		return nil, "", false
	}
	return user, hash, true
}

// guardAccountLimit spends the per-account login budget for key, answering 429 when it is used up.
func guardAccountLimit(rl *RateLimiter, w http.ResponseWriter, r *http.Request, key string) bool {
	if rl == nil {
		return true
	}
	allowed, retry := rl.AllowContext(r.Context(), key)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
	writeAuthError(w, r, http.StatusTooManyRequests, reasonRateLimit)
	return false
}

// swapCheckedPassword writes newHash only while hash is stored, answering
// 500, or 422 when the credential moved meanwhile. ok is false once answered.
func (c *CorePlugin) swapCheckedPassword(w http.ResponseWriter, r *http.Request, store UserStore, setter PasswordSetter, sess *Session, user User, hash, newHash string) bool {
	err := swapPassword(r.Context(), store, setter, sess.UserID, user.GetEmail(), hash, newHash)
	if err == nil {
		return true
	}
	if errors.Is(err, errPasswordMoved) {
		c.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind: "password.change_failed", UserID: sess.UserID, Remote: remoteHost(r),
			Meta: map[string]string{"reason": "credential_changed"},
		})
		writeAuthFieldError(w, r, reasonCurrentPasswordIncorrect, "current_password", schema.Violation{Reason: reasonCurrentMismatch})
		return false
	}
	writeAuthError(w, r, http.StatusInternalServerError, reasonSetPasswordFailed)
	return false
}

// purgeAfterChange drops the reset links, signs the other sessions out and
// drops the mailed sign-ins, each even after the last failed. A failure
// answers 500; it reports whether to go on.
func (c *CorePlugin) purgeAfterChange(w http.ResponseWriter, r *http.Request, sess *Session) bool {
	ctx, remote := r.Context(), remoteHost(r)
	var linkErr error
	if p, ok := c.mgr.Plugin("password-reset"); ok {
		if reset, ok := p.(*PasswordResetPlugin); ok {
			linkErr = reset.dropLinks(ctx, sess.UserID, "password_change", remote)
		}
	}
	revokeErr := c.mgr.revokeUserSessions(ctx, sess.UserID, "password_change", remote)
	linkErr = errors.Join(linkErr, c.mgr.dropMagicLinks(ctx, sess.UserID, "password_change", remote))
	switch {
	case revokeErr != nil:
		writeAuthError(w, r, http.StatusInternalServerError, reasonChangeIncomplete)
		return false
	case linkErr != nil:
		slog.Warn("magic-link purge failed", "reason", "password_change",
			"user_hash", hashedIdentifier(sess.UserID), "err", linkErr)
		writeAuthError(w, r, http.StatusInternalServerError, reasonChangeLinksRemain)
		return false
	}
	return true
}

// finishPasswordChange drops the caller's old session and answers on a fresh one.
func (c *CorePlugin) finishPasswordChange(w http.ResponseWriter, r *http.Request, sess *Session, email, newHash string) {
	ctx := r.Context()
	_ = c.mgr.SessionStore().Delete(ctx, sess.Token)

	writeCredentialHeaders(w)
	if fresh, ok := c.remint(ctx, sess, email, newHash); ok {
		mintSessionCookie(w, c.mgr.Config(), fresh.Token, fresh.ExpiresAt)
	} else {
		mintSessionCookie(w, c.mgr.Config(), "", time.Time{})
	}
	writeAuthJSON(w, r, http.StatusOK, map[string]any{"updated": true}, skipCredentialHeaders)
}

func (c *CorePlugin) remint(ctx context.Context, old *Session, email, newHash string) (*Session, bool) {
	fresh, pending, err := c.mgr.MintSession(ctx, old.UserID, c.mgr.Config().SessionTTL)
	if err != nil {
		slog.Warn("password-change could not re-issue the session", "user_hash", hashedIdentifier(old.UserID), "err", err)
		return nil, false
	}
	if pending {
		marker, ok := c.mgr.SessionStore().(SessionTwoFAMarker)
		if !old.TwoFactorVerified || !ok || marker.MarkTwoFactorVerified(ctx, fresh.Token) != nil {
			_ = c.mgr.SessionStore().Delete(ctx, fresh.Token)
			return nil, false
		}
	}
	if !credentialUnchanged(ctx, c.mgr.UserStore(), email, old.UserID, newHash) {
		undo, cancel := undoContext(ctx)
		defer cancel()
		if err := c.mgr.SessionStore().Delete(undo, fresh.Token); err != nil {
			slog.Warn("password-change: dropping a session re-issued across a credential change failed",
				"user_hash", hashedIdentifier(old.UserID), "err", err)
		}
		return nil, false
	}
	return fresh, true
}

// TwoFactorEnabled reports whether any plugin of the manager asks userID for a
// second step: TwoFAPlugin, a PasskeyPlugin with RequiredFor, or an app's own
// TwoFactorChecker. A page that needs the step asks this, not one plugin.
func (m *AuthManager) TwoFactorEnabled(ctx context.Context, userID string) (bool, error) {
	for _, name := range m.order {
		checker, ok := m.plugins[name].(TwoFactorChecker)
		if !ok {
			continue
		}
		enabled, err := checker.HasTwoFactorEnabled(ctx, userID)
		if err != nil {
			return false, err
		}
		if enabled {
			return true, nil
		}
	}
	return false, nil
}

var errPasswordMoved = errors.New("auth: the password changed during the request")

func swapPassword(ctx context.Context, store UserStore, setter PasswordSetter, userID, email, oldHash, newHash string) error {
	if sw, ok := store.(PasswordSwapper); ok {
		swapped, err := sw.SwapPassword(ctx, userID, oldHash, newHash)
		if err != nil {
			return err
		}
		if !swapped {
			return errPasswordMoved
		}
		return nil
	}
	_, current, err := store.FindByEmail(ctx, email)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(current), []byte(oldHash)) != 1 {
		return errPasswordMoved
	}
	return setter.SetPassword(ctx, userID, newHash)
}

func (m *AuthManager) revokeUserSessions(ctx context.Context, userID, reason, remote string) error {
	purger, ok := m.SessionStore().(SessionUserPurger)
	if !ok {
		return fmt.Errorf("auth: session store %T does not implement SessionUserPurger, so the user's other sessions stay signed in", m.SessionStore())
	}
	n, err := purger.DeleteByUser(ctx, userID)
	if err != nil {
		slog.Warn("session revocation failed", "reason", reason, "user_hash", hashedIdentifier(userID), "err", err)
		return err
	}
	m.emitSecurity(ctx, SecurityEvent{
		Kind: "session.revoked", UserID: userID, Remote: remote,
		Meta: map[string]string{"reason": reason, "count": strconv.Itoa(n)},
	})
	return nil
}

type mailedFlow struct {
	store   MagicLinkTokenStore
	purpose tokenPurpose
	kind    string
}

func (m *AuthManager) mailedFlows() []mailedFlow {
	var flows []mailedFlow
	if p, ok := m.Plugin("magic-link"); ok {
		if mp, ok := p.(*MagicLinkPlugin); ok {
			flows = append(flows, mailedFlow{mp.tokenStore, purposeMagicLink, "magiclink_tokens.purged"})
		}
	}
	if p, ok := m.Plugin("email-code"); ok {
		if ep, ok := p.(*EmailCodePlugin); ok {
			flows = append(flows, mailedFlow{ep.tokenStore, purposeEmailCode, "emailcode_tokens.purged"})
		}
	}
	return flows
}

// WithdrawMailedSignIns ends what was already mailed to email while the account had it: codes and links, which
// name the address, and password-reset links, which name the account. None signs in to a later account.
// One being redeemed at that moment reaches only the account that held the address when it was read. If none did
// and InviteOnly is off, it still finishes as a first sign-in.
func (m *AuthManager) WithdrawMailedSignIns(ctx context.Context, userID, email string) error {
	if userID == "" {
		return errors.New("auth: WithdrawMailedSignIns needs the id of the account that had the address")
	}
	address, err := m.canonicalizeEmail(email)
	if err != nil {
		return err
	}
	var failed error
	if reset, ok := m.plugins["password-reset"].(*PasswordResetPlugin); ok {
		_, supported, err := purgePurposeTokens(ctx, reset.store, purposeReset, userID)
		if err == nil && !supported {
			err = fmt.Errorf("auth: the %s token store does not implement MagicLinkTokenPurger", purposeReset)
		}
		failed = errors.Join(failed, err)
	}
	for _, f := range m.mailedFlows() {
		_, supported, err := purgePurposeTokens(ctx, f.store, f.purpose, address)
		if _, peeks := f.store.(MagicLinkTokenPeeker); err == nil && (!supported || !peeks) {
			err = fmt.Errorf("auth: the %s token store does not implement MagicLinkTokenPurger and MagicLinkTokenPeeker", f.purpose)
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

func (m *AuthManager) dropMagicLinks(ctx context.Context, userID, reason, remote string) error {
	flows := m.mailedFlows()
	if len(flows) == 0 {
		return nil
	}
	user, err := m.UserStore().FindByID(ctx, userID)
	if err != nil {
		return err
	}
	email, err := m.canonicalizeEmail(user.GetEmail())
	if err != nil {
		email = user.GetEmail()
	}
	var failed error
	for _, f := range flows {
		n, supported, err := purgePurposeTokens(ctx, f.store, f.purpose, email)
		switch {
		case err != nil:
			failed = errors.Join(failed, err)
		case !supported:
			slog.Warn("could not drop outstanding mailed sign-ins: token store does not implement MagicLinkTokenPurger",
				"flow", string(f.purpose), "reason", reason, "user_hash", hashedIdentifier(userID))
		case n > 0:
			m.emitSecurity(ctx, SecurityEvent{
				Kind: f.kind, UserID: userID, Remote: remote,
				Meta: map[string]string{"reason": reason, "count": strconv.Itoa(n)},
			})
		}
	}
	return failed
}

func writeAuthFieldError(w http.ResponseWriter, r *http.Request, reason i18n.Phrase, field string, why schema.Violation) {
	ctx := requestContext(r)
	body := handler.ErrorBody(http.StatusUnprocessableEntity, reason.Text(ctx), reason.Code())
	body["fields"], body["field_reasons"] = handler.ViolationBodies(ctx, map[string][]schema.Violation{field: {why}})
	writeAuthJSON(w, r, http.StatusUnprocessableEntity, body)
}
