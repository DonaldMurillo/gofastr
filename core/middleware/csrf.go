package middleware

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// CSRFConfig configures the signed double-submit-cookie CSRF middleware; on a secure request the cookie name gets the __Host- prefix unless NoHostPrefix is set.
type CSRFConfig struct {
	CookieName string
	HeaderName string
	CookiePath string

	// CookieSecure marks the cookie Secure on every request, not only direct TLS or X-Forwarded-Proto: https from a trusted proxy.
	CookieSecure bool

	// TrustedProxies lists peer IPs or CIDRs whose X-Forwarded-Proto: https
	// header is honored; when empty, falls back to AppConfig.TrustedProxies on
	// the request context (clientip.TrustedFrom) and trusts no proxy when
	// neither is configured.
	TrustedProxies []string
	// NoHostPrefix keeps CookieName without the __Host- prefix on secure requests, for a CookiePath other than "/".
	NoHostPrefix bool
	// SecretKey signs tokens; empty uses a per-process random key, which does not survive a restart or span replicas.
	SecretKey []byte
	// AdditionalKeys are also accepted when verifying, so SecretKey can rotate; new tokens are signed with SecretKey.
	AdditionalKeys [][]byte
	// Skip allows the middleware to be bypassed for specific requests.
	Skip func(*http.Request) bool
	// FormField is the form field read when the header is missing on a form-encoded request; default "_csrf".
	FormField string
	// MaxFormBytes caps the form body read for FormField, answering 413 above it; zero or less means 1 MiB.
	MaxFormBytes int64
}

const defaultCSRFMaxFormBytes int64 = 1 << 20

type (
	csrfTokenCtxKey   struct{}
	csrfSubmissionKey struct{}
	csrfSubmission    struct{ header, token string }
)

// TokenFromContext returns the CSRF token the middleware put on ctx, or "" when there is none.
func TokenFromContext(ctx context.Context) string {
	v, _ := ctx.Value(csrfTokenCtxKey{}).(string)
	return v
}

// WithToken returns ctx carrying token as the request's CSRF token, for a page rendered under a context other than the request's own.
func WithToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, csrfTokenCtxKey{}, token)
}

// VerifiedCSRFSubmission returns the header name and raw token an unsafe request passed CSRF with, or ok false when no check passed it; never render the token.
func VerifiedCSRFSubmission(ctx context.Context) (header, token string, ok bool) {
	s, ok := ctx.Value(csrfSubmissionKey{}).(csrfSubmission)
	return s.header, s.token, ok
}

var (
	csrfAutoKeyOnce sync.Once
	csrfAutoKey     []byte
)

func (cfg *CSRFConfig) locate() {
	cfg.HeaderName = cmp.Or(cfg.HeaderName, "X-CSRF-Token")
	cfg.FormField = cmp.Or(cfg.FormField, CSRFFormField)
	cfg.MaxFormBytes = positiveOr(cfg.MaxFormBytes, defaultCSRFMaxFormBytes)
}

func normalizeCSRFConfig(cfg *CSRFConfig) {
	cfg.locate()
	cfg.CookiePath = cmp.Or(cfg.CookiePath, "/")
	if cfg.CookiePath != "/" && (!cfg.NoHostPrefix || strings.HasPrefix(cfg.CookieName, "__Host-")) {
		panic(fmt.Sprintf("csrf: CookiePath %q cannot carry the __Host- prefix, which needs Path=/; set NoHostPrefix to accept a cookie a sibling subdomain can plant", cfg.CookiePath))
	}
	if len(cfg.SecretKey) == 0 {
		csrfAutoKeyOnce.Do(func() {
			k := make([]byte, 32)
			if _, err := rand.Read(k); err != nil {
				panic("csrf: autogenerating SecretKey: " + err.Error())
			}
			csrfAutoKey = k
		})
		cfg.SecretKey = csrfAutoKey
	}
}

func csrfCookieName(cfg CSRFConfig, secure bool) string {
	prefix := secure && !cfg.NoHostPrefix
	if cfg.CookieName != "" {
		if prefix && !strings.HasPrefix(cfg.CookieName, "__Host-") {
			return "__Host-" + cfg.CookieName
		}
		return cfg.CookieName
	}
	if prefix {
		return "__Host-csrf"
	}
	return "csrf_token"
}

func handleSafeCSRF(w http.ResponseWriter, r *http.Request, next http.Handler, cfg CSRFConfig, cookieName string, secure bool) {
	if TokenFromContext(r.Context()) != "" {
		next.ServeHTTP(w, r)
		return
	}
	token := ""
	if existing, err := r.Cookie(cookieName); err == nil && verifySignedTokenAny(existing.Value, cfg.SecretKey, cfg.AdditionalKeys) {
		token = existing.Value
	}
	if token == "" {
		tok, err := generateSignedCSRFToken(cfg.SecretKey)
		if err != nil {
			i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		token = tok
		//gofastr:allow(GOFASTR1404) the double-submit pattern requires a JS-readable cookie: the client reads this value to set the matching header, and an attacker on another origin can do neither. Secure and SameSite are set below.
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: tok, Path: cfg.CookiePath,
			HttpOnly: false, Secure: secure, SameSite: http.SameSiteLaxMode,
		})
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), csrfTokenCtxKey{}, token)))
}

func handleUnsafeCSRF(w http.ResponseWriter, r *http.Request, next http.Handler, cfg CSRFConfig, cookieName string) {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusForbidden, reasonCSRFMissingCookie)
		return
	}
	submitted, err := submittedCSRFToken(r, cfg.HeaderName, cfg.FormField, cfg.MaxFormBytes)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusRequestEntityTooLarge, reasonCSRFFormTooLarge)
		return
	}
	submitted = unmaskCSRFToken(submitted)
	if submitted == "" || subtle.ConstantTimeCompare([]byte(submitted), []byte(cookie.Value)) != 1 {
		i18n.HTTPError(w, r, http.StatusForbidden, reasonCSRFTokenMismatch)
		return
	}
	if !verifySignedTokenAny(cookie.Value, cfg.SecretKey, cfg.AdditionalKeys) {
		i18n.HTTPError(w, r, http.StatusForbidden, reasonCSRFBadSignature)
		return
	}
	ctx := context.WithValue(r.Context(), csrfSubmissionKey{}, csrfSubmission{cfg.HeaderName, submitted})
	next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, csrfTokenCtxKey{}, cookie.Value)))
}

func submittedCSRFToken(r *http.Request, header, field string, maxForm int64) (string, error) {
	if submitted := r.Header.Get(header); submitted != "" || !isFormContentType(r) {
		return submitted, nil
	}
	buf, tooLarge, err := readBodyCapped(r, maxForm)
	if err != nil {
		return "", err
	}
	if tooLarge {
		return "", errors.New("body exceeds cap")
	}
	return parseFormField(buf, r.Header.Get("Content-Type"), field), nil
}

// CSRF returns middleware that sets a signed token cookie on safe methods and answers 403 to an unsafe method whose header or form token does not match a validly signed cookie.
func CSRF(cfg CSRFConfig) Middleware {
	normalizeCSRFConfig(&cfg)
	trusted := clientip.MustParseProxies("middleware: CSRFConfig.TrustedProxies", cfg.TrustedProxies)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (cfg.Skip != nil && cfg.Skip(r)) || isCSPReportPost(r) {
				next.ServeHTTP(w, r)
				return
			}
			secure := requestIsHTTPS(r, cfg.CookieSecure, trusted)
			cookieName := csrfCookieName(cfg, secure)
			switch strings.ToUpper(r.Method) {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				handleSafeCSRF(w, r, next, cfg, cookieName, secure)
			default:
				handleUnsafeCSRF(w, r, next, cfg, cookieName)
			}
		})
	}
}

func isCSPReportPost(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return ct == "application/reports+json" || ct == "application/csp-report"
}

func parseFormField(body []byte, contentType, name string) string {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		if values, err := url.ParseQuery(string(body)); err == nil {
			return values.Get(name)
		}
	case "multipart/form-data":
		if boundary := params["boundary"]; boundary != "" {
			if form, err := multipart.NewReader(bytes.NewReader(body), boundary).ReadForm(int64(len(body))); err == nil {
				defer form.RemoveAll()
				if vs := form.Value[name]; len(vs) > 0 {
					return vs[0]
				}
			}
		}
	}
	return ""
}

func isFormContentType(r *http.Request) bool {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	ct = strings.TrimSpace(strings.ToLower(ct))
	return ct == "application/x-www-form-urlencoded" || ct == "multipart/form-data"
}

// Carries reports whether r sends token, either of them masked or not, where CSRF with cfg looks for it.
func (cfg CSRFConfig) Carries(r *http.Request, token string) bool {
	if token = unmaskCSRFToken(token); token == "" {
		return false
	}
	cfg.locate()
	submitted, err := submittedCSRFToken(r, cfg.HeaderName, cfg.FormField, cfg.MaxFormBytes)
	return err == nil && subtle.ConstantTimeCompare([]byte(unmaskCSRFToken(submitted)), []byte(token)) == 1
}

func signCSRF(random string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(random))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func generateSignedCSRFToken(secret []byte) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	random := base64.RawURLEncoding.EncodeToString(b)
	return random + "." + signCSRF(random, secret), nil
}

func verifySignedTokenAny(value string, primary []byte, additional [][]byte) bool {
	ok := verifySignedCSRFToken(value, primary)
	for _, k := range additional {
		if len(k) > 0 && verifySignedCSRFToken(value, k) {
			ok = true
		}
	}
	return ok
}

func verifySignedCSRFToken(value string, secret []byte) bool {
	random, sig, ok := strings.CutLast(value, ".")
	return ok && random != "" && sig != "" && subtle.ConstantTimeCompare([]byte(sig), []byte(signCSRF(random, secret))) == 1
}

// WarnIfCSRFUnconfigured logs a warning, to slog.Default when logger is nil, if cfg has no SecretKey.
func WarnIfCSRFUnconfigured(cfg CSRFConfig, logger interface{ Warn(msg string, args ...any) }) {
	if len(cfg.SecretKey) > 0 {
		return
	}
	if l, ok := logger.(*slog.Logger); ok && l == nil {
		logger = nil
	}
	const base = "CSRF SecretKey not configured — auto-generated per-process key will not survive restart and will reject form submits across multi-instance deploys"
	if logger == nil {
		slog.Default().Warn(base + ". Set CSRFConfig.SecretKey for production.")
		return
	}
	logger.Warn(base, "recommendation", "set CSRFConfig.SecretKey for production")
}

// SkipBearerAuth returns a CSRFConfig.Skip predicate that skips requests carrying Authorization: Bearer or X-API-Key, never another Authorization scheme.
func SkipBearerAuth() func(*http.Request) bool {
	return func(r *http.Request) bool {
		scheme, _, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
		return (ok && strings.EqualFold(scheme, "bearer")) || r.Header.Get("X-API-Key") != ""
	}
}
