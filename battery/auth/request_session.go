package auth

import (
	"context"
	"errors"
	"net/http"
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
