package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// HasTwoFactorEnabled reports whether RequiredFor names userID. Implements TwoFactorChecker.
func (p *PasskeyPlugin) HasTwoFactorEnabled(ctx context.Context, userID string) (bool, error) {
	if p.config.RequiredFor == nil {
		return false, nil
	}
	return p.config.RequiredFor(ctx, userID)
}

func holdsSignIns(plugin AuthPlugin) bool {
	if pk, ok := plugin.(*PasskeyPlugin); ok {
		return pk.config.RequiredFor != nil
	}
	_, ok := plugin.(TwoFactorChecker)
	return ok
}

func (p *PasskeyPlugin) checkSecondStep(mgr *AuthManager) error {
	if err := checkTwoFactorURL("passkey", "PasskeyConfig.TwoFactorURL", p.config.TwoFactorURL); err != nil {
		return err
	}
	if err := requireTwoFactorURL(mgr, "passkey", "PasskeyConfig.TwoFactorURL", p.config.TwoFactorURL, "a passkey sign-in", "OnSuccessURL"); err != nil {
		return err
	}
	if p.config.RequiredFor == nil {
		return nil
	}
	for _, name := range mgr.order {
		if other := mgr.plugins[name]; other != AuthPlugin(p) && holdsSignIns(other) {
			return fmt.Errorf("auth: passkey plugin: PasskeyConfig.RequiredFor cannot run next to %q: a session records that a second factor passed, not which one, so either would stand in for the other; use one of them", name)
		}
	}
	if _, keeps := p.store.(PasskeyLastKeeper); !keeps {
		return fmt.Errorf("auth: passkey plugin: PasskeyConfig.RequiredFor needs a passkey store that implements auth.PasskeyLastKeeper, and %T does not", p.store)
	}
	store := mgr.SessionStore()
	_, holds := store.(SessionPendingMarker)
	_, releases := store.(SessionTwoFAMarker)
	if !holds || !releases {
		return fmt.Errorf("auth: passkey plugin: PasskeyConfig.RequiredFor needs a session store that implements auth.SessionPendingMarker and auth.SessionTwoFAMarker, and %T does not", store)
	}
	return nil
}

//gofastr:mustuse pending
func (p *PasskeyPlugin) mintPasskeySession(ctx context.Context, userID string) (sess *Session, pending bool, err error) {
	sess, pending, err = p.mgr.MintSession(ctx, userID, p.mgr.Config().SessionTTL)
	if err != nil || !pending || p.config.RequiredFor == nil {
		return sess, pending, err
	}
	marker, ok := p.mgr.SessionStore().(SessionTwoFAMarker)
	if !ok {
		err = fmt.Errorf("session store %T cannot mark a session verified", p.mgr.SessionStore())
	} else {
		err = marker.MarkTwoFactorVerified(ctx, sess.Token)
	}
	if err != nil {
		p.dropSession(ctx, sess)
		return nil, false, fmt.Errorf("%w: %s", ErrTwoFactorEnforcement, err)
	}
	sess.TwoFactorVerified, sess.PendingTwoFactor = true, false
	return sess, false, nil
}

func (p *PasskeyPlugin) dropSession(ctx context.Context, sess *Session) {
	undo, cancel := undoContext(ctx)
	defer cancel()
	if err := p.mgr.SessionStore().Delete(undo, sess.Token); err != nil && !errors.Is(err, ErrSessionNotFound) {
		slog.Warn("auth: dropping a session a passkey sign-in replaced failed",
			"user_hash", hashedIdentifier(sess.UserID), "err", err)
	}
}

func (p *PasskeyPlugin) dropPending(r *http.Request, userID string) {
	for _, s := range p.mgr.requestSessions(r) {
		if s.PendingTwoFactor && s.UserID == userID {
			p.dropSession(r.Context(), s)
		}
	}
}

func (p *PasskeyPlugin) registerSession(w http.ResponseWriter, r *http.Request) (sess *Session, first, ok bool) {
	if rejectInProcessAccountOperation(w, r) || rejectDelegatedCaller(w, r) {
		return nil, false, false
	}
	sess, status, reason := p.fullSession(r)
	if sess != nil {
		return sess, false, true
	}
	if status == http.StatusForbidden && p.config.RequiredFor != nil {
		sess, status, reason = p.firstPasskeySession(r)
		if sess != nil {
			return sess, true, true
		}
	}
	writeAuthError(w, r, status, reason)
	return nil, false, false
}

func (p *PasskeyPlugin) firstPasskeySession(r *http.Request) (*Session, int, i18n.Phrase) {
	sess, err := p.mgr.requestSession(r, false)
	if err != nil {
		return nil, http.StatusUnauthorized, reasonNotAuthenticated
	}
	held, err := p.store.ListPasskeys(r.Context(), sess.UserID)
	if err != nil {
		return nil, http.StatusInternalServerError, reasonPasskeyLookupFailed
	}
	if len(held) > 0 {
		return nil, http.StatusForbidden, reason2faRequired
	}
	return sess, 0, i18n.Phrase{}
}

// Waiting names the account whose sign-in on this browser waits for a passkey, "" when none does,
// and whether that account has yet to add its first.
func (p *PasskeyPlugin) Waiting(r *http.Request) (userID string, first bool, err error) {
	if p.config.RequiredFor == nil {
		return "", false, nil
	}
	sess, err := p.mgr.requestSession(r, true)
	if err != nil || !sess.PendingTwoFactor {
		return "", false, nil
	}
	held, err := p.store.ListPasskeys(r.Context(), sess.UserID)
	if err != nil {
		return "", false, fmt.Errorf("auth: passkeys of a waiting sign-in: %w", err)
	}
	return sess.UserID, len(held) == 0, nil
}

func (p *PasskeyPlugin) finishWithFirstPasskey(w http.ResponseWriter, r *http.Request, held *Session, cred PasskeyCredential) (string, bool) {
	fresh, pending, err := p.mintPasskeySession(r.Context(), cred.UserID)
	if err != nil || pending {
		writeAuthError(w, r, http.StatusInternalServerError, reasonSessionCreateFailed)
		return "", false
	}
	if !p.passkeyStillHeld(w, r, cred, fresh) {
		return "", false
	}
	p.dropSession(r.Context(), held)
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind: "login.succeeded", UserID: cred.UserID, Remote: remoteHost(r),
		Meta: map[string]string{"via": "passkey", "first": "true"},
	})
	mintSessionCookie(w, p.mgr.Config(), fresh.Token, fresh.ExpiresAt)
	return p.nextPage(r), true
}

func (p *PasskeyPlugin) nextPage(r *http.Request) string {
	return handler.SafeRelativePathOr(r.URL.Query().Get("next"), safeRedirectURL(p.config.OnSuccessURL))
}

func (m *AuthManager) passkeyRequired(ctx context.Context, userID string) (bool, error) {
	plugin, ok := m.Plugin("passkey")
	if !ok {
		return false, nil
	}
	pp, ok := plugin.(*PasskeyPlugin)
	if !ok {
		return false, nil
	}
	return pp.HasTwoFactorEnabled(ctx, userID)
}

func heldAt(page, next string) string {
	page = safeRedirectURL(page)
	at, err := url.Parse(page)
	if err != nil || next == "" {
		return page
	}
	q := at.Query()
	q.Set("next", next)
	at.RawQuery = q.Encode()
	return at.String()
}
