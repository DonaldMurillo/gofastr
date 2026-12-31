package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

// SessionMiddlewareOption tunes SessionMiddleware.
type SessionMiddlewareOption func(*sessionMiddlewareOpts)

type sessionMiddlewareOpts struct {
	logger *slog.Logger
}

type sessionAssuranceKey struct{}

type sessionAssurance struct {
	manager     *AuthManager
	tenantID    string
	tenantBound bool
	userID      string
	verified    bool
	unread      bool // a store failed, so whose session it is is not known
}

// WithSessionLogger sets the logger for cookie and external sessions. A nil logger disables logging.
func WithSessionLogger(l *slog.Logger) SessionMiddlewareOption {
	return func(o *sessionMiddlewareOpts) { o.logger = l }
}

func sessionLogger(opts []SessionMiddlewareOption) *slog.Logger {
	o := sessionMiddlewareOpts{logger: slog.Default()}
	for _, fn := range opts {
		fn(&o)
	}
	if o.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return o.logger
}

// SessionMiddleware puts the user behind the session cookie, if any, in the request context.
func SessionMiddleware(mgr *AuthManager, opts ...SessionMiddlewareOption) middleware.Middleware {
	if mgr == nil {
		panic("auth.SessionMiddleware: mgr is nil")
	}
	if mgr.UserStore() == nil {
		panic("auth.SessionMiddleware: AuthManager has no UserStore: set AuthConfig.UserStore before constructing the middleware. Without it, every request would log a WARN and proceed anonymously, making the middleware useless.")
	}
	mgr.markResolving()
	log := sessionLogger(opts)
	anon := func(w http.ResponseWriter, r *http.Request, next http.Handler, unread bool) {
		if _, embedded := embed.GrantFromContext(r.Context()); embedded || framework.IsInProcessRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx := handler.SetUser(r.Context(), nil)
		ctx = context.WithValue(ctx, sessionAssuranceKey{}, false)
		if unread {
			ctx = handler.WithPrincipalCheck(ctx, func(ctx context.Context) (context.Context, bool) { return ctx, false })
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			cfg := mgr.Config()

			tokens := sessionCookieCandidates(r, cfg.SessionCookie)
			user, assurance, ok := resolveSessionCandidates(ctx, mgr, tokens, "", log)
			if ok {
				ctx = handler.SetCredential(handler.SetUser(ctx, user), credentialDigest(tokens))
				ctx = context.WithValue(ctx, sessionAssuranceKey{}, assurance)
				ctx = handler.WithPrincipalCheck(ctx, sessionRecheck(mgr, tokens, assurance, log))
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if target, ok := sameOriginTarget(r); ok && withheldCookieArrival(r, cfg.SessionCookie) {
				refusalCtx, refused := handler.TrackSessionRefusal(ctx)
				r = r.WithContext(refusalCtx)
				w = &arrivalHopWriter{ResponseWriter: w, r: r, pages: cfg.Pages, target: target, refused: refused}
			}
			anon(w, r, next, assurance.unread)
		})
	}
}

// ExternalSession identifies one host-owned sign-in. ID is a stable, unique
// sign-in identifier scoped to its issuer. Resolve verifies that same session
// and returns its current user, (nil, nil) when signed out, or an error when
// verification is unavailable. It must be safe to call after the initial
// request, without retaining the request or its body.
type ExternalSession struct {
	ID      string
	Resolve func(context.Context) (User, error)
}

// ExternalSessionMiddleware adapts a host's session verifier to GoFastr's
// session, role and ownership checks. Use it as the sole session authority.
// A zero ExternalSession means no credentials. Provider errors fail closed.
func ExternalSessionMiddleware(source func(*http.Request) (ExternalSession, error), opts ...SessionMiddlewareOption) middleware.Middleware {
	if source == nil {
		panic("auth: ExternalSessionMiddleware requires a session source")
	}
	log := sessionLogger(opts)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if _, embedded := embed.GrantFromContext(ctx); embedded || framework.IsInProcessRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			session, err := source(r)
			if err != nil {
				// Provider errors can contain credentials.
				err = errors.New("external session source failed")
			} else {
				ctx, err = session.bind(ctx, log)
			}
			if err != nil {
				log.WarnContext(ctx, "auth: external session refused", "reason", err)
				writeAuthError(w, r, http.StatusServiceUnavailable, reasonTryAgainShortly)
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (s ExternalSession) bind(ctx context.Context, log *slog.Logger) (context.Context, error) {
	ctx = context.WithValue(ctx, sessionAssuranceKey{}, false)
	if s.ID == "" && s.Resolve == nil {
		return handler.SetUser(ctx, nil), nil
	}
	if strings.TrimSpace(s.ID) == "" || s.Resolve == nil {
		return ctx, errors.New("auth: incomplete external session")
	}
	tenant := handler.GetTenantID(ctx)
	user, err := s.Resolve(ctx)
	if err != nil {
		return ctx, errors.New("external session lookup failed")
	}
	if embed.IsNilValue(user) {
		return handler.SetUser(ctx, nil), nil
	}
	id := user.GetID()
	if strings.TrimSpace(id) == "" {
		return ctx, errors.New("auth: external session returned an empty user ID")
	}
	digest := credentialDigest([]string{"external", s.ID})
	ctx = handler.SetCredential(handler.SetUser(ctx, user), digest)
	return handler.WithPrincipalCheck(ctx, func(current context.Context) (context.Context, bool) {
		fresh, err := s.Resolve(handler.SetTenantID(current, tenant))
		if err != nil {
			log.WarnContext(current, "auth: external session recheck failed")
			return current, false
		}
		if embed.IsNilValue(fresh) || fresh.GetID() != id {
			return current, false
		}
		refreshed := handler.SetCredential(handler.SetUser(current, fresh), digest)
		return context.WithValue(refreshed, sessionAssuranceKey{}, false), true
	}), nil
}

// SessionManager returns the manager whose SessionMiddleware found the request's user, nil when none did,
// and whether that session passed the two-factor challenge.
func SessionManager(ctx context.Context) (mgr *AuthManager, twoFactor bool) {
	assurance, _ := ctx.Value(sessionAssuranceKey{}).(sessionAssurance)
	return assurance.manager, assurance.verified
}

func credentialDigest(tokens []string) string {
	sum := sha256.Sum256([]byte(strings.Join(tokens, "\n")))
	return hex.EncodeToString(sum[:])
}

func sessionRecheck(mgr *AuthManager, tokens []string, principal sessionAssurance, log *slog.Logger) handler.PrincipalCheck {
	return func(ctx context.Context) (context.Context, bool) {
		lookupContext := ctx
		if principal.tenantBound {
			lookupContext = handler.SetTenantID(lookupContext, principal.tenantID)
		}
		user, assurance, ok := resolveSessionCandidates(lookupContext, mgr, tokens, principal.userID, log)
		if !ok {
			return ctx, false
		}
		ctx = handler.SetCredential(handler.SetUser(ctx, user), credentialDigest(tokens))
		return context.WithValue(ctx, sessionAssuranceKey{}, assurance), true
	}
}

func resolveSessionCandidates(ctx context.Context, mgr *AuthManager, tokens []string, userID string, log *slog.Logger) (User, sessionAssurance, bool) {
	var user User
	var assurance sessionAssurance
	for _, token := range tokens {
		if user != nil {
			session, err := mgr.SessionStore().Get(ctx, token)
			if err == nil && session != nil && session.UserID == assurance.userID && !session.PendingTwoFactor {
				assurance.verified = assurance.verified || session.TwoFactorVerified
			}
			continue
		}
		candidate, candidateAssurance, ok := resolveSessionUser(ctx, mgr, token, log)
		assurance.unread = assurance.unread || candidateAssurance.unread
		if !ok || userID != "" && candidateAssurance.userID != userID {
			continue
		}
		user = candidate
		assurance = candidateAssurance
	}
	return user, assurance, user != nil
}

const maxSessionCookieCandidates = 8

func sessionCookieCandidates(r *http.Request, name string) []string {
	var out []string
	for _, c := range r.CookiesNamed(name) {
		if c.Value == "" || slices.Contains(out, c.Value) {
			continue
		}
		out = append(out, c.Value)
		if len(out) == maxSessionCookieCandidates {
			break
		}
	}
	return out
}

func resolveSessionUser(ctx context.Context, mgr *AuthManager, token string, log *slog.Logger) (User, sessionAssurance, bool) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sess, err := mgr.SessionStore().Get(ctx, token)
	if errors.Is(err, ErrSessionNotFound) {
		log.Debug("session: not found in store", "err", err.Error())
		return nil, sessionAssurance{}, false
	}
	if err != nil {
		log.Warn("session: store lookup failed: request degraded to anonymous", "err", err.Error())
		return nil, sessionAssurance{unread: true}, false
	}
	if sess == nil {
		log.Debug("session: store returned nil session for cookie")
		return nil, sessionAssurance{}, false
	}
	if sess.PendingTwoFactor {
		log.Debug("session: pending 2FA, request degraded to anonymous", "user_id", sess.UserID)
		return nil, sessionAssurance{}, false
	}
	user, unread := sessionUser(ctx, mgr.UserStore(), sess.UserID, log)
	if user == nil {
		return nil, sessionAssurance{unread: unread}, false
	}
	assurance := sessionAssurance{manager: mgr, userID: sess.UserID, verified: sess.TwoFactorVerified, tenantBound: !mgr.globalSessionLookup()}
	if assurance.tenantBound {
		assurance.tenantID = handler.GetTenantID(ctx)
	}
	return user, assurance, true
}

// sessionUser is the user a session names, nil when there is none. unread says
// the store failed, so whether there is one is not known.
func sessionUser(ctx context.Context, store UserStore, id string, log *slog.Logger) (user User, unread bool) {
	if store == nil {
		log.Warn("session: UserStore not configured on AuthManager: session cookie can't be resolved",
			"recommendation", "set AuthConfig.UserStore at init")
		return nil, false
	}
	user, err := store.FindByID(ctx, id)
	if errors.Is(err, ErrUserNotFound) {
		log.Debug("session: user not found for session", "user_id", id)
		return nil, false
	}
	if err != nil {
		log.Warn("session: user-store lookup failed: request degraded to anonymous", "user_id", id, "err", err.Error())
		return nil, true
	}
	if user == nil {
		log.Debug("session: user-store returned nil for session", "user_id", id)
	}
	return user, false
}

// RequireSession refuses a request with no session-loaded user (an API-token caller included) with 401.
func RequireSession(opts ...RequireSessionOption) middleware.Middleware {
	o := requireSessionOptions{}
	for _, fn := range opts {
		fn(&o)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if u := GetCurrentUser(r.Context()); u != nil {
				if _, tokenAuth := TokenScopes(r.Context()); tokenAuth {
					handler.WriteError(w, r, handler.Fail(http.StatusUnauthorized, reasonSessionRequired))
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if o.failHTMLPath != "" {
				if matches, _ := mediatype.AcceptsAnyHeader(r.Header, "text/html", "application/xhtml+xml"); matches {
					handler.NoteSessionRefusal(r.Context())
					http.Redirect(w, r, o.failHTMLPath, http.StatusSeeOther)
					return
				}
			}
			handler.WriteError(w, r, handler.Fail(http.StatusUnauthorized, reasonLoginRequired))
		})
	}
}

// RequireSessionOption configures RequireSession.
type RequireSessionOption func(*requireSessionOptions)

type requireSessionOptions struct {
	failHTMLPath string
}

// WithRedirectOnFail sends refused HTML requests to path with a 303 instead of a 401.
func WithRedirectOnFail(path string) RequireSessionOption {
	return func(o *requireSessionOptions) { o.failHTMLPath = path }
}
