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

// mailboxProof is a redeemed mailed token: the address it proves and, when the token store can be read before
// it is redeemed, the account that held the address then ("" for none).
type mailboxProof struct {
	email, holder string
	bound         bool
}

// admits refuses an account that took the address after the token was read: WithdrawMailedSignIns, called while
// a sign-in is between its redeem and its lookup, has no token left to end. Where anyone may register, two first
// sign-ins for one address race to create its account, and both reach it.
func (p mailboxProof) admits(userID string, inviteOnly bool) bool {
	return !p.bound || p.holder == userID || p.holder == "" && !inviteOnly
}

func (m *AuthManager) redeemMailbox(ctx context.Context, store MagicLinkTokenStore, purpose tokenPurpose, token string) (mailboxProof, *mailboxSignInRefusal) {
	stale := &mailboxSignInRefusal{stale: true, reason: reasonInvalidToken}
	var proof mailboxProof
	peeker, peeks := store.(MagicLinkTokenPeeker)
	if users := m.UserStore(); peeks && users != nil {
		raw, err := peeker.PeekToken(ctx, token)
		email, ours := peekPurposePayload(raw, purpose)
		if err != nil || !ours {
			return proof, stale
		}
		switch user, _, err := users.FindByEmail(ctx, email); {
		case err == nil:
			proof.holder = user.GetID()
		case !errors.Is(err, ErrUserNotFound):
			return proof, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
		}
		proof.bound = true
	}
	email, err := redeemPurposeToken(ctx, store, purpose, token)
	if err != nil {
		return proof, stale
	}
	proof.email = email
	return proof, nil
}

func (m *AuthManager) signInMailboxOwner(ctx context.Context, r *http.Request, proof mailboxProof, via string) (User, *Session, bool, *mailboxSignInRefusal) {
	email := proof.email
	userStore := m.UserStore()
	if userStore == nil {
		return nil, nil, false, &mailboxSignInRefusal{reason: reasonUserStoreNotConfigured}
	}
	user, hash, created, refused := m.mailboxAccount(ctx, userStore, proof)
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

func (m *AuthManager) mailboxAccount(ctx context.Context, userStore UserStore, proof mailboxProof) (user User, hash string, created bool, refused *mailboxSignInRefusal) {
	email, inviteOnly := proof.email, m.Config().InviteOnly
	stale := &mailboxSignInRefusal{stale: true, reason: reasonInvalidToken}
	user, hash, err := userStore.FindByEmail(ctx, email)
	if err == nil {
		if !proof.admits(user.GetID(), inviteOnly) {
			return nil, "", false, stale
		}
		return user, hash, false, nil
	}
	if !errors.Is(err, ErrUserNotFound) {
		return nil, "", false, &mailboxSignInRefusal{reason: reasonUserLookupFailed}
	}
	if inviteOnly || !proof.admits("", inviteOnly) {
		return nil, "", false, stale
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
	if !proof.admits(user.GetID(), inviteOnly) {
		return nil, "", false, stale
	}
	return user, hash, false, nil
}

func createWithoutPassword(ctx context.Context, store UserStore, email string, roles []string) (User, error) {
	if creator, ok := store.(OAuthUserCreator); ok {
		return creator.CreateUserNoPassword(ctx, email, roles)
	}
	return store.CreateUser(ctx, email, placeholderPasswordHash(), roles)
}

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
