package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// EmailVerifiedChecker reports whether a user proved their address.
type EmailVerifiedChecker interface {
	IsEmailVerified(ctx context.Context, userID string) (bool, error)
}

// PasswordClearer replaces a user's password with a fresh unusable hash and records none set.
type PasswordClearer interface {
	ClearPassword(ctx context.Context, userID string) error
}

type claimTools struct {
	verifier EmailVerifier
	purger   SessionUserPurger
	lister   AccountLister
	unlinker AccountUnlinker
	clearer  PasswordClearer
	setter   PasswordSetter
}

func (m *AuthManager) prepareClaimTools(clearPassword bool) (claimTools, error) {
	store := m.UserStore()
	verifier, ok := store.(EmailVerifier)
	if !ok {
		return claimTools{}, errors.New("user store does not implement EmailVerifier")
	}
	purger, ok := m.SessionStore().(SessionUserPurger)
	if !ok {
		return claimTools{}, errors.New("session store does not implement SessionUserPurger")
	}
	lister, unlinker, err := oauthUnlinkTools(store)
	if err != nil {
		return claimTools{}, err
	}
	clearer, _ := store.(PasswordClearer)
	setter, _ := store.(PasswordSetter)
	if clearPassword && clearer == nil && setter == nil {
		return claimTools{}, errors.New("user store implements neither PasswordClearer nor PasswordSetter")
	}
	return claimTools{
		verifier: verifier,
		purger:   purger,
		lister:   lister,
		unlinker: unlinker,
		clearer:  clearer,
		setter:   setter,
	}, nil
}

type claimSummary struct {
	sessions     int
	tokens       int
	unlinked     int
	passkeys     int
	twofaRemoved bool
}

func appendClaimErr(failed *[]error, label string, err error) {
	if err != nil {
		*failed = append(*failed, fmt.Errorf("%s: %w", label, err))
	}
}

func (m *AuthManager) evictClaimedCredentials(ctx context.Context, userID string, tools claimTools, clearPassword bool) (claimSummary, error) {
	var failed []error

	early, err := tools.purger.DeleteByUser(ctx, userID)
	appendClaimErr(&failed, "revoke sessions", err)

	earlyTwoFA, err := m.purgeUserTwoFA(ctx, userID)
	appendClaimErr(&failed, "remove 2fa", err)

	removed, err := m.unlinkAllOAuth(ctx, userID, tools.lister, tools.unlinker)
	if err != nil {
		failed = append(failed, err)
	}
	tokenErr := m.dropProviderTokens(ctx, userID, removed)

	if clearPassword {
		appendClaimErr(&failed, "clear password", clearOrPlaceholder(ctx, tools.clearer, tools.setter, userID))
	}

	passkeys, err := m.purgeUserPasskeys(ctx, userID)
	appendClaimErr(&failed, "remove passkeys", err)

	tokens, _, err := m.revokeUserAPITokens(ctx, userID)
	appendClaimErr(&failed, "revoke API tokens", err)

	late, err := tools.purger.DeleteByUser(ctx, userID)
	appendClaimErr(&failed, "revoke sessions", err)

	lateTwoFA, err := m.purgeUserTwoFA(ctx, userID)
	appendClaimErr(&failed, "remove 2fa", err)

	appendClaimErr(&failed, "drop provider tokens", tokenErr)
	if len(failed) > 0 {
		return claimSummary{}, errors.Join(failed...)
	}
	return claimSummary{
		sessions:     early + late,
		tokens:       tokens,
		unlinked:     len(removed),
		passkeys:     passkeys,
		twofaRemoved: earlyTwoFA || lateTwoFA,
	}, nil
}

func (m *AuthManager) purgeUserTwoFA(ctx context.Context, userID string) (bool, error) {
	plugin, ok := m.Plugin("twofa")
	if !ok {
		return false, nil
	}
	tp, ok := plugin.(*TwoFAPlugin)
	if !ok || tp.store == nil {
		return false, nil
	}
	existing, err := tp.store.GetTwoFA(ctx, userID)
	if err != nil {
		return false, err
	}
	if err := tp.store.DeleteTwoFA(ctx, userID); err != nil {
		return false, err
	}
	return existing != nil, nil
}

func (m *AuthManager) claimAccount(ctx context.Context, userID, via, remote string, clearPassword bool) error {
	tools, err := m.prepareClaimTools(clearPassword)
	if err != nil {
		return err
	}
	summary, err := m.evictClaimedCredentials(ctx, userID, tools, clearPassword)
	if err != nil {
		return err
	}
	if err := tools.verifier.MarkEmailVerified(ctx, userID); err != nil {
		return fmt.Errorf("mark verified: %w", err)
	}

	m.emitSecurity(ctx, SecurityEvent{
		Kind:   "account.claimed",
		UserID: userID,
		Remote: remote,
		Meta: map[string]string{
			"via":                 via,
			"password_cleared":    strconv.FormatBool(clearPassword),
			"sessions_revoked":    strconv.Itoa(summary.sessions),
			"tokens_revoked":      strconv.Itoa(summary.tokens),
			"oauth_links_removed": strconv.Itoa(summary.unlinked),
			"passkeys_removed":    strconv.Itoa(summary.passkeys),
			"twofa_removed":       strconv.FormatBool(summary.twofaRemoved),
		},
	})
	return nil
}

func oauthUnlinkTools(store UserStore) (AccountLister, AccountUnlinker, error) {
	if _, isLinker := store.(OAuthLinker); !isLinker {
		return nil, nil, nil
	}
	lister, lok := store.(AccountLister)
	unlinker, uok := store.(AccountUnlinker)
	if !lok || !uok {
		return nil, nil, errors.New("user store links OAuth identities but cannot list and unlink them")
	}
	return lister, unlinker, nil
}

func (m *AuthManager) unlinkAllOAuth(ctx context.Context, userID string, lister AccountLister, unlinker AccountUnlinker) ([]string, error) {
	if lister == nil {
		return nil, nil
	}
	accts, err := lister.ListAccounts(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list OAuth links: %w", err)
	}
	var tokens OAuthTokenStore
	if op, err := PluginAs[*OAuth2Plugin](m, "oauth2"); err == nil {
		tokens = op.TokenStore()
	}
	var removed []string
	var failed []error
	for _, a := range accts {
		if err := unlinker.UnlinkOAuth(ctx, userID, a.Provider); err != nil {
			failed = append(failed, fmt.Errorf("unlink %s: %w", a.Provider, err))
			continue
		}
		removed = append(removed, a.Provider)
		if tokens != nil {
			if err := tokens.Delete(ctx, userID, a.Provider); err != nil {
				failed = append(failed, fmt.Errorf("delete %s provider tokens: %w", a.Provider, err))
			}
		}
	}
	return removed, errors.Join(failed...)
}

func clearOrPlaceholder(ctx context.Context, clearer PasswordClearer, setter PasswordSetter, userID string) error {
	if clearer != nil {
		return clearer.ClearPassword(ctx, userID)
	}
	placeholder, err := newPlaceholderHash()
	if err != nil {
		return err
	}
	return setter.SetPassword(ctx, userID, placeholder)
}

func (m *AuthManager) dropProviderTokens(ctx context.Context, userID string, unlinked []string) error {
	op, err := PluginAs[*OAuth2Plugin](m, "oauth2")
	if err != nil {
		return nil
	}
	ts := op.TokenStore()
	if ts == nil {
		return nil
	}
	keys := append(op.providerKeys(), unlinked...)
	slices.Sort(keys)
	var errs []error
	for _, key := range slices.Compact(keys) {
		if err := ts.Delete(ctx, userID, key); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	return errors.Join(errs...)
}
