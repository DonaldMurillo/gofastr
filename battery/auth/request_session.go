package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

var errNoRequestSession = errors.New("no session")

func (m *AuthManager) requestSessions(r *http.Request) []*Session {
	sessionRejected := sessionMiddlewareRejected(r.Context())
	var out []*Session
	for _, token := range sessionCookieCandidates(r, m.Config().SessionCookie) {
		sess, err := m.SessionStore().Get(r.Context(), token)
		if err != nil || sess == nil || sess.UserID == "" {
			continue
		}
		if sessionRejected && !sess.PendingTwoFactor {
			continue
		}
		s := *sess
		s.Token = token
		out = append(out, &s)
	}
	return out
}

func sessionMiddlewareRejected(ctx context.Context) bool {
	v, ok := ctx.Value(sessionAssuranceKey{}).(bool)
	return ok && !v
}

func (m *AuthManager) requestSession(r *http.Request, preferPending bool) (*Session, error) {
	sessions := m.requestSessions(r)
	if u := GetCurrentUser(r.Context()); u != nil {
		sessions = filterSessionsByUser(sessions, u.GetID())
	}
	if len(sessions) == 0 {
		return nil, errNoRequestSession
	}
	return pickSession(sessions, preferPending), nil
}

func filterSessionsByUser(sessions []*Session, userID string) []*Session {
	mine := sessions[:0]
	for _, s := range sessions {
		if s.UserID == userID {
			mine = append(mine, s)
		}
	}
	return mine
}

func pickSession(sessions []*Session, preferPending bool) *Session {
	var fallback *Session
	for _, s := range sessions {
		if s.PendingTwoFactor != preferPending {
			continue
		}
		if preferPending || s.TwoFactorVerified {
			return s
		}
		if fallback == nil {
			fallback = s
		}
	}
	if fallback != nil {
		return fallback
	}
	return sessions[0]
}

func (m *AuthManager) checkSecondFactor(ctx context.Context, sess *Session, lookupErrReason i18n.Phrase) (int, i18n.Phrase, bool) {
	if sess.PendingTwoFactor {
		return http.StatusForbidden, reason2faRequired, false
	}
	if sess.TwoFactorVerified {
		return 0, i18n.Phrase{}, true
	}
	on, err := m.twoFactorEnabled(ctx, sess.UserID)
	if err != nil {
		return http.StatusInternalServerError, lookupErrReason, false
	}
	if on {
		return http.StatusForbidden, reason2faRequired, false
	}
	return 0, i18n.Phrase{}, true
}

func (m *AuthManager) sessionPassedSecondFactor(w http.ResponseWriter, r *http.Request, sess *Session) bool {
	status, reason, ok := m.checkSecondFactor(r.Context(), sess, reason2faLookupFailed)
	if !ok {
		writeAuthError(w, r, status, reason)
	}
	return ok
}

func (m *AuthManager) checkInteractiveSession(r *http.Request, unauthReason i18n.Phrase) (*Session, int, i18n.Phrase) {
	sess, err := m.requestSession(r, false)
	if err != nil {
		return nil, http.StatusUnauthorized, unauthReason
	}
	if status, reason, ok := m.checkSessionUser(r.Context(), sess.UserID); !ok {
		return nil, status, reason
	}
	if status, reason, ok := m.checkSecondFactor(r.Context(), sess, reason2faLookupFailed); !ok {
		return nil, status, reason
	}
	return sess, 0, i18n.Phrase{}
}

func (m *AuthManager) requireInteractiveSession(w http.ResponseWriter, r *http.Request, unauthReason i18n.Phrase) (*Session, bool) {
	if rejectInProcessAccountOperation(w, r) || rejectDelegatedCaller(w, r) {
		return nil, false
	}
	sess, status, reason := m.checkInteractiveSession(r, unauthReason)
	if sess == nil {
		writeAuthError(w, r, status, reason)
		return nil, false
	}
	return sess, true
}

func (m *AuthManager) mintSessionOrRefuse(w http.ResponseWriter, r *http.Request, userID, email string, failMeta map[string]string) (*Session, bool, bool) {
	sess, pending, err := m.MintSession(r.Context(), userID, m.Config().SessionTTL)
	if errors.Is(err, ErrTwoFactorEnforcement) {
		m.emitSecurity(r.Context(), SecurityEvent{
			Kind: "login.failed", UserID: userID, Email: email, Remote: remoteHost(r), Meta: failMeta,
		})
		writeAuthError(w, r, http.StatusInternalServerError, reasonTwoFactorUnavailable)
		return nil, false, false
	}
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonSessionCreateFailed)
		return nil, false, false
	}
	return sess, pending, true
}
