package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

type mailboxSignInRefusal struct {
	stale  bool
	reason i18n.Phrase
}

func (r *mailboxSignInRefusal) status() int {
	if r.stale {
		return http.StatusUnauthorized
	}
	return http.StatusInternalServerError
}

func (m *AuthManager) signInMailboxOwner(ctx context.Context, r *http.Request, email, via string) (User, *Session, bool, *mailboxSignInRefusal) {
	userStore := m.UserStore()
	if userStore == nil {
		return nil, nil, false, &mailboxSignInRefusal{reason: reasonUserStoreNotConfigured}
	}
	user, hash, created, refused := m.mailboxAccount(ctx, userStore, email)
	if refused != nil {
		return nil, nil, false, refused
	}
	claimed, refused := m.proveMailbox(ctx, r, userStore, user, created, via)
	if refused != nil {
		return nil, nil, false, refused
	}
	if created || claimed {
		var err error
		if _, hash, err = userStore.FindByEmail(ctx, email); err != nil {
			return nil, nil, false, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
		}
	}
	sess, pending, refused := m.mintMailboxSession(ctx, r, userStore, user, email, hash, via)
	if refused != nil {
		return nil, nil, false, refused
	}
	return user, sess, pending, nil
}

// mailboxAccount finds the account for email, or creates it unless the app is invite only.
func (m *AuthManager) mailboxAccount(ctx context.Context, userStore UserStore, email string) (user User, hash string, created bool, refused *mailboxSignInRefusal) {
	user, hash, err := userStore.FindByEmail(ctx, email)
	if err == nil {
		return user, hash, false, nil
	}
	if !errors.Is(err, ErrUserNotFound) {
		return nil, "", false, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
	}
	if m.Config().InviteOnly {
		return nil, "", false, &mailboxSignInRefusal{stale: true, reason: reasonInvalidToken}
	}
	user, err = createWithoutPassword(ctx, userStore, email, m.DefaultRoles())
	if err == nil {
		return user, "", true, nil
	}
	if !errors.Is(err, ErrEmailTaken) {
		return nil, "", false, &mailboxSignInRefusal{reason: reasonFailedToCreateUser}
	}
	if user, hash, err = userStore.FindByEmail(ctx, email); err != nil {
		return nil, "", false, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
	}
	return user, hash, false, nil
}

// createWithoutPassword creates an account nobody can sign in to with a password.
func createWithoutPassword(ctx context.Context, store UserStore, email string, roles []string) (User, error) {
	if creator, ok := store.(OAuthUserCreator); ok {
		return creator.CreateUserNoPassword(ctx, email, roles)
	}
	return store.CreateUser(ctx, email, placeholderPasswordHash(), roles)
}

// proveMailbox records that the caller owns the address: a new account is marked verified, and an
// unverified one is claimed from whoever made it.
func (m *AuthManager) proveMailbox(ctx context.Context, r *http.Request, userStore UserStore, user User, created bool, via string) (claimed bool, refused *mailboxSignInRefusal) {
	if created {
		if verifier, ok := userStore.(EmailVerifier); ok && verifier.MarkEmailVerified(ctx, user.GetID()) != nil {
			return false, &mailboxSignInRefusal{reason: reasonFailedToMarkEmailVerified}
		}
		return false, nil
	}
	checker, ok := userStore.(EmailVerifiedChecker)
	if !ok {
		return false, &mailboxSignInRefusal{reason: reasonStoreNoVerifiedChecker}
	}
	verified, err := checker.IsEmailVerified(ctx, user.GetID())
	if err != nil {
		return false, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
	}
	if verified {
		return false, nil
	}
	if err := m.claimAccount(ctx, user.GetID(), via, remoteHost(r), true); err != nil {
		slog.Warn("auth: account claim failed",
			"via", via, "user_hash", hashedIdentifier(user.GetID()), "err", err)
		return false, &mailboxSignInRefusal{reason: reasonAccountClaimFailed}
	}
	return true, nil
}

// mintMailboxSession opens the session, and drops it when the credential changed meanwhile.
func (m *AuthManager) mintMailboxSession(ctx context.Context, r *http.Request, userStore UserStore, user User, email, hash, via string) (*Session, bool, *mailboxSignInRefusal) {
	sess, pending, err := m.MintSession(ctx, user.GetID(), m.Config().SessionTTL)
	if errors.Is(err, ErrTwoFactorEnforcement) {
		m.emitSecurity(ctx, SecurityEvent{
			Kind: "login.failed", UserID: user.GetID(), Email: email, Remote: remoteHost(r),
			Meta: map[string]string{"reason": "twofa_failclosed", "via": via},
		})
		return nil, false, &mailboxSignInRefusal{reason: reasonTwoFactorUnavailable}
	}
	if err != nil {
		return nil, false, &mailboxSignInRefusal{reason: reasonSessionCreateFailed}
	}
	if !credentialUnchanged(ctx, userStore, email, user.GetID(), hash) {
		if err := m.SessionStore().Delete(ctx, sess.Token); err != nil {
			slog.Warn("auth: dropping a session minted under a stale credential failed",
				"via", via, "user_hash", hashedIdentifier(user.GetID()), "err", err)
		}
		return nil, false, &mailboxSignInRefusal{stale: true, reason: reasonInvalidToken}
	}
	return sess, pending, nil
}
