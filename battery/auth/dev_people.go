package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

// devSessionTTL bounds a session the dev tools mint, which nobody signs out of.
const devSessionTTL = time.Hour

var errNoDevStore = errors.New("auth: no UserStore is configured")

// devPeople is the manager as gofastr dev's MCP tools see it.
type devPeople struct{ m *AuthManager }

func (p devPeople) DevUsers(ctx context.Context, limit int) ([]framework.DevUser, int, error) {
	users, total, err := p.m.ListUsers(ctx, ListUsersOptions{Limit: limit})
	if err != nil {
		return nil, 0, err
	}
	out := make([]framework.DevUser, 0, len(users))
	for _, u := range users {
		out = append(out, devUser(u))
	}
	return out, total, nil
}

func devUser(u User) framework.DevUser {
	return framework.DevUser{ID: u.GetID(), Email: u.GetEmail(), Roles: u.GetRoles()}
}

func (p devPeople) DevCreateUser(ctx context.Context, email, password string, roles []string) (framework.DevUser, error) {
	store := p.m.UserStore()
	if store == nil {
		return framework.DevUser{}, errNoDevStore
	}
	email, err := p.m.CanonicalEmail(email)
	if err != nil {
		return framework.DevUser{}, err
	}
	if password == "" {
		password = rand.Text()
	}
	hash, err := HashPassword(password)
	if err != nil {
		return framework.DevUser{}, err
	}
	if roles == nil {
		roles = p.m.DefaultRoles()
	}
	u, err := store.CreateUser(ctx, email, hash, roles)
	if err != nil {
		return framework.DevUser{}, err
	}
	if len(roles) == 0 {
		// EntityUserStore.CreateUser stores an empty list as ["user"].
		if err := store.UpdateRoles(ctx, u.GetID(), roles); err != nil {
			return framework.DevUser{}, err
		}
	}
	return devUser(u), nil
}

func (p devPeople) DevSession(ctx context.Context, who string) (*http.Cookie, error) {
	u, err := p.find(ctx, who)
	if err != nil {
		return nil, err
	}
	sess, pending, err := p.m.MintSession(ctx, u.GetID(), devSessionTTL)
	if err != nil {
		return nil, err
	}
	if pending {
		if err := p.m.SessionStore().Delete(ctx, sess.Token); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s has a second factor on, which a dev session does not skip: use another user", who)
	}
	w := httptest.NewRecorder()
	mintSessionCookie(w, p.m.Config(), sess.Token, sess.ExpiresAt)
	return w.Result().Cookies()[0], nil
}

func (p devPeople) find(ctx context.Context, who string) (User, error) {
	store := p.m.UserStore()
	if store == nil {
		return nil, errNoDevStore
	}
	if email, err := p.m.CanonicalEmail(who); err == nil {
		if u, _, err := store.FindByEmail(ctx, email); err == nil {
			return u, nil
		} else if !errors.Is(err, ErrUserNotFound) {
			return nil, err
		}
	}
	u, err := store.FindByID(ctx, who)
	if errors.Is(err, ErrUserNotFound) {
		return nil, fmt.Errorf("no user has the email or id %q; dev_users lists them", who)
	}
	return u, err
}
