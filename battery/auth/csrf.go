package auth

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"html/template"
	"net/http"
	"os"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

// CSRFCookieName is the cookie name battery/auth uses by default.
const CSRFCookieName = "auth_csrf"

// CSRFFormField is the hidden-input name CSRFInputHTML emits.
const CSRFFormField = middleware.CSRFFormField

// CSRFHeaderName is the request header name JavaScript clients use.
const CSRFHeaderName = "X-CSRF-Token"

// BrowserCSRFPrefix starts the name of the cookie of a browser build, after "__Host-" if it has that.
const BrowserCSRFPrefix = "gofastr_"

const browserCSRFPurpose = "gofastr/auth/csrf/v1"

// CSRF returns double-submit-cookie CSRF middleware for unsafe methods, skipping bearer, embed and in-process requests.
// In a browser build the cookie's name starts with "gofastr_", so that a server of the same origin keeps its own,
// and the key defaults to one made from GOFASTR_SECRET, so that open pages outlive the worker that drew them.
func CSRF(opts ...CSRFOption) middleware.Middleware {
	cfg := middleware.CSRFConfig{
		CookieName: CSRFCookieName,
		HeaderName: CSRFHeaderName,
		FormField:  CSRFFormField,
		Skip:       middleware.SkipAny(middleware.SkipBearerAuth(), embed.CSRFExempt, framework.IsInProcessRequest),
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	if inBrowser() {
		return browserCSRF(cfg)
	}
	return middleware.CSRF(cfg)
}

func inBrowser() bool { return os.Getenv("GOFASTR_WASM_HOST") == "browser" }

func browserCSRF(cfg middleware.CSRFConfig) middleware.Middleware {
	cfg.CookieName = BrowserCSRFPrefix + cfg.CookieName
	if secret := os.Getenv("GOFASTR_SECRET"); len(cfg.SecretKey) == 0 && secret != "" {
		key, err := hkdf.Key(sha256.New, []byte(secret), nil, browserCSRFPurpose, 32)
		if err != nil {
			panic("auth: make the CSRF key: " + err.Error())
		}
		cfg.SecretKey = key
	}
	check := middleware.CSRF(cfg)
	return func(next http.Handler) http.Handler {
		checked := check(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if other, _ := r.Context().Value(serverCSRFKey{}).(string); cfg.Carries(r, other) {
				r = r.Clone(r.Context())
				r.Header.Set(cfg.HeaderName, firstCookie(r, "__Host-"+cfg.CookieName, cfg.CookieName))
			}
			checked.ServeHTTP(w, r)
		})
	}
}

type serverCSRFKey struct{}

// WithServerCSRFToken has CSRF, in a browser build, take a request that sends token, which the server gave this browser,
// as one with the app's own. A page of the app holds the server's after it showed one of the server's.
func WithServerCSRFToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, serverCSRFKey{}, token)
}

func firstCookie(r *http.Request, names ...string) string {
	for _, name := range names {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// CSRFOption configures the auth CSRF middleware.
type CSRFOption func(*middleware.CSRFConfig)

// WithCSRFSecret sets the token HMAC key; without it a per-process random key is used.
func WithCSRFSecret(key []byte) CSRFOption {
	return func(c *middleware.CSRFConfig) { c.SecretKey = key }
}

// WithCSRFCookieSecure marks the CSRF cookie Secure.
func WithCSRFCookieSecure(secure bool) CSRFOption {
	return func(c *middleware.CSRFConfig) { c.CookieSecure = secure }
}

// WithCSRFCookieName overrides the cookie name. Defaults to "auth_csrf".
func WithCSRFCookieName(name string) CSRFOption {
	return func(c *middleware.CSRFConfig) { c.CookieName = name }
}

// WithDevCSRFKey loads or creates a stable dev HMAC key at path; use WithCSRFSecret in production.
func WithDevCSRFKey(path string) CSRFOption {
	key, err := middleware.DevCSRFKeyFromFile(path)
	if err != nil {
		panic("auth: WithDevCSRFKey: " + err.Error())
	}
	return WithCSRFSecret(key)
}

// WithCSRFSkipPaths exempts the path prefixes from CSRF, keeping the earlier skips.
func WithCSRFSkipPaths(prefixes ...string) CSRFOption {
	return func(c *middleware.CSRFConfig) {
		skipper := middleware.NewCSRFSkipper()
		skipper.Add(prefixes...)
		prior := c.Skip
		if prior == nil {
			c.Skip = skipper.Skip
			return
		}
		c.Skip = middleware.SkipAny(prior, skipper.Skip)
	}
}

// CSRFToken returns the request's CSRF token, freshly masked, from the context first and then the __Host- cookie before the bare one.
func CSRFToken(r *http.Request) string {
	if tok := middleware.TokenFromContext(r.Context()); tok != "" {
		return middleware.MaskCSRFToken(tok)
	}
	name := CSRFCookieName
	if inBrowser() {
		name = BrowserCSRFPrefix + name
	}
	return middleware.MaskCSRFToken(firstCookie(r, "__Host-"+name, name))
}

// CSRFInputHTML returns the hidden CSRF input for the request, or "" when it has no token.
func CSRFInputHTML(r *http.Request) template.HTML {
	return template.HTML(middleware.CSRFHiddenInput(CSRFToken(r)))
}

// CSRFTokenFromCtx returns the masked CSRF token the middleware stashed on ctx, or "".
func CSRFTokenFromCtx(ctx context.Context) string {
	return middleware.MaskCSRFToken(middleware.TokenFromContext(ctx))
}

// CSRFInputFromCtx is CSRFInputHTML from a context.
func CSRFInputFromCtx(ctx context.Context) template.HTML {
	return template.HTML(middleware.CSRFHiddenInput(CSRFTokenFromCtx(ctx)))
}

// crossSiteForm reports whether r is a forgeable browser form post from
// another site. The gate is handler.IsForgeableRequest, NOT the
// Content-Type alone: a form with enctype="text/plain" and a bodyless
// fetch() POST are CORS-simple, preflight-free CSRF vehicles exactly
// like a urlencoded form. handler.IsCrossSiteRequest is the repo's one
// cross-site predicate (Sec-Fetch-Site first; "same-site" falls through
// to the Origin-host compare — a sibling subdomain is same-site while
// its Origin names another host, and the SameSite session cookie still
// attaches). Non-browser clients (curl, tests, native apps) send neither
func crossSiteForm(r *http.Request) bool {
	return handler.IsForgeableRequest(r) && handler.IsCrossSiteRequest(r)
}

// RejectCrossSiteForm refuses a browser cross-site submission to a
// mutating route and reports whether it wrote a response. Batteries that
// answer with i18n.HTTPError share this copy; the CSRF middleware is an
// optional app-level add-on, so a battery that serves mutating posts
// without it must still refuse the forgeable cross-site shape itself.
func RejectCrossSiteForm(w http.ResponseWriter, r *http.Request) bool {
	if !crossSiteForm(r) {
		return false
	}
	i18n.HTTPError(w, r, http.StatusForbidden, handler.ReasonCrossSiteRefused)
	return true
}
