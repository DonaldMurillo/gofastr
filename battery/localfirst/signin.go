package localfirst

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/sqlite/guard"
)

var errUnsure = errors.New("localfirst: the server has yet to say who is signed in")

// signIn has the app's own sign-in find the copy's person: under Config.Auth
// the copy has one session, and the server's word for everything about it.
func (d *device) signIn() {
	mgr := d.cfg.Auth
	if mgr == nil {
		return
	}
	mgr.SetSessionStore(copySessions{mgr.SessionStore(), d})
	mgr.SetUserStore(copyUsers{mgr.UserStore(), d})
	if p, err := auth.PluginAs[*auth.TwoFAPlugin](mgr, "twofa"); err == nil {
		p.SetStore(copyFactors{auth.NewMemoryTwoFAStore(), d})
	}
}

// asPerson is r as one of the person s names, whom the app may ask for again.
func (d *device) asPerson(r *http.Request, s session) *http.Request {
	ctx := handler.SetUser(r.Context(), s.User)
	if s.Tenant != "" {
		ctx = handler.SetTenantID(ctx, s.Tenant)
	}
	ctx = handler.AddPrincipalCheck(ctx, func(ctx context.Context) (context.Context, bool) {
		now := d.now()
		return ctx, now.settled() && now.isOf(s)
	})
	ctx = guard.With(ctx, d.stillOf(s))
	r = r.Clone(ctx)
	if d.cfg.Auth == nil {
		return r
	}
	// Ahead of what the browser sent, as some code reads the first of a name.
	own := d.cfg.Auth.Config().SessionCookie + "=" + d.token + s.Copy
	all := strings.Join(append([]string{own}, r.Header.Values("Cookie")...), "; ")
	r.Header.Set("Cookie", textsafe.SanitizeControlBytes(all))
	return r
}

// stillOf refuses SQL once the copy is no longer the person's s names, also
// when its request goes on, and has who empties the copy wait for it.
func (d *device) stillOf(s session) guard.Enter {
	return func(ctx context.Context, inTx bool) (leave func(), err error) {
		limit := gateLimit
		if inTx {
			limit = 0 // the transaction may keep the database from the one to wait for
		}
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		if _, leave, err = d.sqlGate.enter(ctx); err != nil {
			return nil, err
		}
		if now := d.now(); !now.isOf(s) {
			leave()
			return nil, errLeft
		}
		return leave, nil
	}
}

// isOf reports whether s is of was's person, in the same tenant.
func (s *session) isOf(was session) bool {
	return s.User != nil && was.User != nil && s.User.ID == was.User.ID && s.Tenant == was.Tenant
}

func (s *session) settled() bool { return s.Ready && !s.Unsure && s.Other == nil }

type copySessions struct {
	auth.SessionStore
	d *device
}

// Get finds the session asPerson adds. While a request is answered the copy
// stays its person's, whatever the server has yet to say.
func (c copySessions) Get(ctx context.Context, token string) (*auth.Session, error) {
	now := c.d.now()
	if of, ours := strings.CutPrefix(token, c.d.token); !ours || of != now.Copy || now.User == nil {
		return nil, auth.ErrSessionNotFound
	}
	if !now.settled() && !visiting(ctx) {
		return nil, errUnsure
	}
	at := time.Now()
	return &auth.Session{Token: token, UserID: now.User.ID, TwoFactorVerified: now.User.Factor == factorPassed,
		CreatedAt: at, ExpiresAt: at.Add(c.d.cfg.Auth.Config().SessionTTL)}, nil
}

type copyUsers struct {
	auth.UserStore
	d *device
}

func (c copyUsers) FindByID(ctx context.Context, id string) (auth.User, error) {
	if u := c.d.now().User; u != nil && u.ID == id {
		return &auth.BasicUser{ID: u.ID, Email: u.Email, Roles: slices.Clone(u.Roles)}, nil
	}
	return c.UserStore.FindByID(ctx, id)
}

type copyFactors struct {
	*auth.MemoryTwoFAStore
	d *device
}

func (c copyFactors) GetTwoFA(_ context.Context, id string) (*auth.TwoFAState, error) {
	if u := c.d.now().User; u != nil && u.ID == id && u.Factor != "" {
		return &auth.TwoFAState{Enabled: true, Verified: true}, nil
	}
	return nil, nil
}

var isToken = middleware.SkipBearerAuth()

// otherSignIn reports a request that brings a credential of its own, which only the server can check.
func otherSignIn(r *http.Request) bool { return isToken(r) || r.Header.Get(embed.GrantHeader) != "" }

// sentToken is where a page sends its token. The browser holds the whole body as it is.
var sentToken = middleware.CSRFConfig{MaxFormBytes: math.MaxInt64}

// formOfServer reports a form sent from a page the server drew, by its token.
func formOfServer(r *http.Request, s session) bool {
	return isNavigation(r) && unsafeMethod(r) && sentToken.Carries(r, s.CSRF)
}

// learnToken asks the server for its token when r sends one the server gave this
// browser since: the browser has it in a cookie, and this copy does not know it.
func (d *device) learnToken(r *http.Request) {
	s := d.now()
	if !s.Ready || !unsafeMethod(r) || sentToken.Carries(r, s.CSRF) {
		return
	}
	if slices.ContainsFunc(r.Cookies(), func(c *http.Cookie) bool {
		own := strings.HasPrefix(strings.TrimPrefix(c.Name, "__Host-"), auth.BrowserCSRFPrefix)
		return !own && sentToken.Carries(r, c.Value)
	}) {
		d.askFor(r.Context(), d.greet)
	}
}

const tokenPath = Path + "/token"

type checkKey struct{}

// check is what the app's own CSRF check makes of a request.
type check struct {
	passed bool
	token  string // the copy's, for the cookie the request has
}

// checked sends r to serveToken by method, through the app's own middleware. A GET
// leaves r its body, which that middleware may read.
func checked(r *http.Request, next http.Handler, method string) (made check) {
	r = r.Clone(context.WithValue(r.Context(), checkKey{}, &made))
	if r.Method, r.URL.Path = method, tokenPath; method == http.MethodGet {
		r.Body, r.ContentLength = http.NoBody, 0
	}
	next.ServeHTTP(unread{http.Header{}}, r)
	return made
}

func serveToken(w http.ResponseWriter, r *http.Request) {
	if made, ok := r.Context().Value(checkKey{}).(*check); ok {
		_, _, made.passed = middleware.VerifiedCSRFSubmission(r.Context())
		made.token = csrfToken(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// signed reports whether r, once it is withOwnToken, passes the app's own CSRF check.
func (d *device) signed(r *http.Request, next http.Handler, s session) bool {
	ctx := context.WithValue(r.Context(), visitKey{}, &visit{cancel: func() {}, done: make(chan struct{})})
	return checked(withOwnToken(d.asPerson(r.WithContext(ctx), s), next, s.CSRF), next, http.MethodPost).passed
}

// withOwnToken gives r the copy's token in place of the server's, which a page
// of the copy sends after a part of it came from there. No other site knows the
// server's, and the app's own check then holds r to the copy's cookie.
func withOwnToken(r *http.Request, next http.Handler, server string) *http.Request {
	if !unsafeMethod(r) || !sentToken.Carries(r, server) {
		return r
	}
	own := checked(r, next, http.MethodGet).token
	r = r.Clone(r.Context())
	r.Header.Set(auth.CSRFHeaderName, own)
	return r
}

type unread struct{ header http.Header }

func (u unread) Header() http.Header         { return u.header }
func (u unread) Write(b []byte) (int, error) { return len(b), nil }
func (u unread) WriteHeader(int)             {}

// strange reports a session that Config.Auth does not know.
func (s *server) strange(ctx context.Context) bool {
	mgr, _ := auth.SessionManager(ctx)
	if mgr == nil || mgr == s.auth {
		return false
	}
	s.app.Logger().ErrorContext(ctx, "localfirst: battery/auth signs people in, but not through Config.Auth, so no browser gets a copy",
		"fix", "set Config.Auth to the *auth.AuthManager you gave auth.SessionMiddleware")
	return true
}

// factor is how who's second factor stands in the session of ctx.
func (s *server) factor(ctx context.Context, who string) (string, error) {
	mgr, passed := auth.SessionManager(ctx)
	if mgr == nil {
		return "", nil
	}
	p, err := auth.PluginAs[*auth.TwoFAPlugin](mgr, "twofa")
	if err != nil {
		return "", nil
	}
	on, err := p.HasTwoFactorEnabled(ctx, who)
	switch {
	case err != nil || !on:
		return "", err
	case passed:
		return factorPassed, nil
	}
	return factorOn, nil
}
