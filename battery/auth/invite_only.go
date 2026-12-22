package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

var errNotInvited = errors.New("auth: AuthConfig.InviteOnly is set and no account has this address")

// MagicLinkOptions shapes a link CreateLink mints.
type MagicLinkOptions struct {
	// TTL is how long the link works; zero means MagicLinkConfig.TokenTTL.
	TTL time.Duration

	// Next is the same-origin path the sign-in lands on; "" means OnSuccessURL.
	Next string
}

// CreateLink returns a one-time sign-in link for email, for the app to put in its own mail.
func (p *MagicLinkPlugin) CreateLink(ctx context.Context, email string, opts MagicLinkOptions) (string, error) {
	if p.mgr == nil {
		return "", errors.New("auth: magic-link plugin: CreateLink called before Init")
	}
	address, err := p.mgr.canonicalizeEmail(email)
	if err != nil {
		return "", err
	}
	if address == "" || len(address) > maxEmailLen {
		return "", errors.New("auth: CreateLink needs an email address")
	}
	if opts.Next != "" && !handler.IsSafeRelativePath(opts.Next) {
		return "", fmt.Errorf("auth: CreateLink: Next %q is not a same-origin path", opts.Next)
	}
	admitted, err := p.mgr.admitsAddress(ctx, address)
	if err != nil {
		return "", fmt.Errorf("auth: CreateLink: look up the account: %w", err)
	}
	if !admitted {
		return "", errNotInvited
	}
	token, err := createPurposeToken(ctx, p.tokenStore, purposeMagicLink, address, cmp.Or(opts.TTL, p.config.TokenTTL))
	if err != nil {
		return "", fmt.Errorf("auth: CreateLink: %w", err)
	}
	return p.linkURL(token, opts.Next), nil
}

func (p *MagicLinkPlugin) linkURL(token, next string) string {
	q := url.Values{"token": {token}}
	if next != "" {
		q.Set("next", next)
	}
	return p.config.BaseURL + p.mgr.Config().BasePath + "/magic-link/verify?" + q.Encode()
}

// admitsAddress reports whether a mailed sign-in may go ahead for email: always, or with InviteOnly only for an account that exists.
func (m *AuthManager) admitsAddress(ctx context.Context, email string) (bool, error) {
	if !m.Config().InviteOnly {
		return true, nil
	}
	store := m.UserStore()
	if store == nil {
		return false, errors.New("auth: no UserStore")
	}
	u, _, err := store.FindByEmail(ctx, email)
	if errors.Is(err, ErrUserNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u != nil, nil
}

// mailInvited queues send for an address with an account and drops it for any other.
// Both return at once, so the answer's timing says nothing about who has an account.
func (m *AuthManager) mailInvited(w http.ResponseWriter, r *http.Request, q *mailQueue, email string, send func(context.Context) error) bool {
	admitted, err := m.admitsAddress(r.Context(), email)
	if err != nil {
		slog.Warn("auth: invite-only account lookup failed: not sending", "plugin", q.name, "err", err)
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
		return false
	}
	if !admitted {
		return true
	}
	q.enqueue(r.Context(), email, func(ctx context.Context) {
		if err := send(ctx); err != nil {
			slog.Warn("auth: sign-in mail failed", "plugin", q.name, "email_hash", hashedIdentifier(email), "err", err)
		}
	})
	return true
}
