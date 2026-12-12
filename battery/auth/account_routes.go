package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

func rejectInProcessAccountOperation(w http.ResponseWriter, r *http.Request) bool {
	if !framework.IsInProcessRequest(r) {
		return false
	}
	writeAuthError(w, r, http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden))
	return true
}

func rejectDelegatedCaller(w http.ResponseWriter, r *http.Request) bool {
	if _, tokenAuth := TokenScopes(r.Context()); tokenAuth {
		writeAuthError(w, r, http.StatusUnauthorized, reasonSessionRequired)
		return true
	}
	if _, embedded := embed.GrantFromContext(r.Context()); embedded {
		writeAuthError(w, r, http.StatusUnauthorized, reasonSessionRequired)
		return true
	}
	return false
}

func (m *AuthManager) checkSessionUser(ctx context.Context, userID string) (int, i18n.Phrase, bool) {
	store := m.UserStore()
	if store == nil {
		return 0, i18n.Phrase{}, true
	}
	u, err := store.FindByID(ctx, userID)
	if errors.Is(err, ErrUserNotFound) || (err == nil && u == nil) {
		return http.StatusUnauthorized, reasonInvalidSession, false
	}
	if err != nil {
		return http.StatusInternalServerError, reasonUserLookupFailed, false
	}
	return 0, i18n.Phrase{}, true
}

func (m *AuthManager) requireSessionUser(w http.ResponseWriter, r *http.Request, userID string) bool {
	status, reason, ok := m.checkSessionUser(r.Context(), userID)
	if !ok {
		writeAuthError(w, r, status, reason)
	}
	return ok
}

func browserAccountOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rejectInProcessAccountOperation(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}
