package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// CorePlugin serves password login, logout, me, register and password change.
type CorePlugin struct {
	mgr               *AuthManager
	loginLimit        *RateLimiter
	loginLimitAccount *RateLimiter
	registerLimit     *RateLimiter
	notices           *mailQueue
	twoFactorURL      string
	clearSiteData     string
}

var _ AuthPluginOnStop = (*CorePlugin)(nil)

const loginAccountScope = "login_account"

// NewCorePlugin creates the core auth plugin.
func NewCorePlugin() *CorePlugin {
	return &CorePlugin{notices: newMailQueue("core"), clearSiteData: defaultLogoutClearSiteData}
}

const defaultLogoutClearSiteData = `"cache", "storage"`

var clearSiteDataDirectives = map[string]bool{
	"cache": true, "cookies": true, "storage": true, "executionContexts": true,
	"clientHints": true, "prefetchCache": true, "prerenderCache": true, "*": true,
}

// WithLogoutClearSiteData sets the Clear-Site-Data types logout sends (none sends no header); it panics on an unknown type.
func (c *CorePlugin) WithLogoutClearSiteData(directives ...string) *CorePlugin {
	quoted := make([]string, 0, len(directives))
	for _, d := range directives {
		if !clearSiteDataDirectives[d] {
			panic("auth: WithLogoutClearSiteData: unknown Clear-Site-Data type " + strconv.Quote(d))
		}
		quoted = append(quoted, `"`+d+`"`)
	}
	c.clearSiteData = strings.Join(quoted, ", ")
	return c
}

// WithTwoFactorURL sets the same-origin page a form login of a 2FA account goes to; Init requires it next to a 2FA plugin.
func (c *CorePlugin) WithTwoFactorURL(path string) *CorePlugin {
	c.twoFactorURL = path
	return c
}

// OnStop stops the duplicate-registration notices; ctx bounds the wait.
func (c *CorePlugin) OnStop(ctx context.Context) error {
	return c.notices.stop(ctx)
}

// Name returns the plugin name.
func (c *CorePlugin) Name() string { return "core" }

// Init builds the login and register limiters.
func (c *CorePlugin) Init(mgr *AuthManager) error {
	c.mgr = mgr
	if err := initTwoFactorRedirect(mgr, "core", "WithTwoFactorURL", "NewCorePlugin().WithTwoFactorURL", c.twoFactorURL, "a form login", "its next page"); err != nil {
		return err
	}
	cfg := mgr.Config()
	if cfg.LoginRateLimit != nil {
		ipCfg := *cfg.LoginRateLimit
		ipCfg.DevMode = cfg.DevMode
		c.loginLimit = newScopedRateLimiter(ipCfg, "login_ip")
	}
	if cfg.LoginRateLimitPerAccount != nil {
		c.loginLimitAccount = newScopedRateLimiter(*cfg.LoginRateLimitPerAccount, loginAccountScope)
	}
	if cfg.RegisterRateLimit != nil {
		c.registerLimit = newScopedRateLimiter(*cfg.RegisterRateLimit, "register")
	}
	return nil
}

// RegisterRoutes mounts login, logout, me, register and password under basePath.
func (c *CorePlugin) RegisterRoutes(r *router.Router, basePath string) {
	r = r.Group("", browserAccountOnly)
	r.Post(basePath+"/login", c.loginHandler())
	r.Post(basePath+"/logout", c.logoutHandler())
	r.Get(basePath+"/me", c.meHandler())
	if !c.mgr.Config().InviteOnly {
		r.Post(basePath+"/register", c.registerHandler())
	}
	r.Post(basePath+"/password", c.changePasswordHandler())
}

func rejectCrossSiteForm(w http.ResponseWriter, r *http.Request) bool {
	if !crossSiteForm(r) {
		return false
	}
	writeFormAuthError(w, r, http.StatusForbidden, reasonCrossSiteRequest)
	return true
}

func guardAuthLimit(rl *RateLimiter, w http.ResponseWriter, r *http.Request) bool {
	if rl == nil {
		return true
	}
	allowed, retry := rl.AllowContext(r.Context(), rl.clientIP(r))
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
	if isFormRequest(r) {
		writeFormAuthError(w, r, http.StatusTooManyRequests, reasonRateLimit)
	} else {
		writeAuthError(w, r, http.StatusTooManyRequests, reasonRateLimit)
	}
	return false
}

func mintSessionCookie(w http.ResponseWriter, cfg AuthConfig, token string, expires time.Time) {
	c := &http.Cookie{
		Name:     cfg.SessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   cfg.SessionSecure,
		SameSite: http.SameSiteStrictMode,
	}
	if token == "" {
		c.Expires = time.Unix(0, 0)
		c.MaxAge = -1
	} else {
		c.Expires = expires
	}
	http.SetCookie(w, c)
}

func flowCookieName(secure bool, prodName, devName string) string {
	if secure {
		return prodName
	}
	return devName
}

func setFlowCookie(w http.ResponseWriter, name, value string, secure bool, sameSite http.SameSite, ttl time.Duration) {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: sameSite,
		MaxAge:   int(ttl / time.Second),
	}
	if value == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0)
	}
	http.SetCookie(w, c)
}

func renderMailBody(ctx context.Context, link string, tmpl func(context.Context, string) string) string {
	if tmpl != nil {
		return tmpl(ctx, link)
	}
	return link
}

func deliverOrDevLog(w http.ResponseWriter, r *http.Request, plugin, email, secretField, secretVal string, devMode bool, unavailReason i18n.Phrase, send func() bool) bool {
	if send != nil {
		return send()
	}
	if devMode {
		slog.Info(plugin+" dev",
			"plugin", plugin,
			"email_hash", hashedIdentifier(email),
			secretField, hashedIdentifier(secretVal))
		return true
	}
	writeAuthError(w, r, http.StatusServiceUnavailable, unavailReason)
	return false
}

func (c *CorePlugin) loginHandler() http.HandlerFunc { return c.serveLogin }

func (c *CorePlugin) serveLogin(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) || refuseUndecodedMediaType(w, r, true) {
		return
	}
	if !guardAuthLimit(c.loginLimit, w, r) {
		return
	}
	email, password, isForm, ok := decodeAuthCredentials(w, r, c.mgr.canonicalizeEmail)
	if !ok {
		return
	}
	if email == "" || password == "" {
		refuseLogin(w, r, isForm, http.StatusBadRequest, reasonCredentialsRequired)
		return
	}
	if !c.allowLoginAccount(w, r, email, isForm) {
		return
	}
	store := c.mgr.UserStore()
	if store == nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserStoreNotConfigured)
		return
	}
	user, hash, ok := c.verifyLoginUser(w, r, store, email, password, isForm)
	if !ok {
		return
	}
	sess, pendingTwoFA, ok := c.mintLoginSession(w, r, store, user, email, hash, isForm)
	if !ok {
		return
	}
	c.finishLogin(w, r, user, email, hash, sess, pendingTwoFA, isForm)
}

func refuseLogin(w http.ResponseWriter, r *http.Request, isForm bool, status int, why i18n.Phrase) {
	if isForm {
		writeLoginFormError(w, r, status, why)
		return
	}
	writeAuthError(w, r, status, why)
}

func (c *CorePlugin) failLogin(w http.ResponseWriter, r *http.Request, isForm bool, userID, email, reason string, status int, why i18n.Phrase) {
	c.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "login.failed",
		UserID: userID,
		Email:  email,
		Remote: remoteHost(r),
		Meta:   map[string]string{"reason": reason},
	})
	refuseLogin(w, r, isForm, status, why)
}

func (c *CorePlugin) allowLoginAccount(w http.ResponseWriter, r *http.Request, email string, isForm bool) bool {
	if c.loginLimitAccount == nil {
		return true
	}
	allowed, retry := c.loginLimitAccount.AllowContext(r.Context(), "account:"+email)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
	refuseLogin(w, r, isForm, http.StatusTooManyRequests, reasonRateLimit)
	return false
}

func (c *CorePlugin) verifyLoginUser(w http.ResponseWriter, r *http.Request, store UserStore, email, password string, isForm bool) (User, string, bool) {
	user, hash, err := store.FindByEmail(r.Context(), email)
	if err != nil {
		_ = verifyPassword(password, dummyHashFor(DefaultHasher))
		c.failLogin(w, r, isForm, "", email, "bad_credentials", http.StatusUnauthorized, reasonInvalidCredentials)
		return nil, "", false
	}
	if !verifyPassword(password, hash) {
		c.failLogin(w, r, isForm, user.GetID(), email, "bad_credentials", http.StatusUnauthorized, reasonInvalidCredentials)
		return nil, "", false
	}
	return user, hash, true
}

func (c *CorePlugin) mintLoginSession(w http.ResponseWriter, r *http.Request, store UserStore, user User, email, hash string, isForm bool) (*Session, bool, bool) {
	sess, pendingTwoFA, err := c.mgr.MintSession(r.Context(), user.GetID(), c.mgr.Config().SessionTTL)
	if err != nil && !errors.Is(err, ErrTwoFactorEnforcement) {
		writeAuthError(w, r, http.StatusInternalServerError, reasonSessionCreateFailed)
		return nil, false, false
	}
	if err != nil {
		c.failLogin(w, r, isForm, user.GetID(), email, "twofa_failclosed", http.StatusInternalServerError, reasonTwoFactorUnavailable)
		return nil, false, false
	}
	if !credentialUnchanged(r.Context(), store, email, user.GetID(), hash) {
		if err := c.mgr.SessionStore().Delete(r.Context(), sess.Token); err != nil {
			slog.Warn("auth: dropping a session minted under a stale password failed",
				"user_hash", hashedIdentifier(user.GetID()), "err", err)
		}
		c.failLogin(w, r, isForm, user.GetID(), email, "credential_changed", http.StatusUnauthorized, reasonInvalidCredentials)
		return nil, false, false
	}
	return sess, pendingTwoFA, true
}

func (c *CorePlugin) finishLogin(w http.ResponseWriter, r *http.Request, user User, email, hash string, sess *Session, pendingTwoFA, isForm bool) {
	kind := "login.succeeded"
	if pendingTwoFA {
		kind = "login.pending_2fa"
	}
	c.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind: kind, UserID: user.GetID(), Email: email, Remote: remoteHost(r),
	})
	cfg := c.mgr.Config()
	mintSessionCookie(w, cfg, sess.Token, sess.ExpiresAt)
	if isForm {
		dest := successRedirect(w, r, "/")
		if pendingTwoFA {
			dest = safeRedirectURL(c.twoFactorURL)
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}
	resp := map[string]any{
		"user": map[string]any{
			"id":    user.GetID(),
			"email": user.GetEmail(),
			"roles": user.GetRoles(),
		},
	}
	if c.mgr.JWT() != nil && !pendingTwoFA && !cfg.CookieOnly {
		if token, err := c.mgr.JWT().generateToken(user, hash); err == nil {
			resp["token"] = token
		}
	}
	if pendingTwoFA {
		resp["two_factor_required"] = true
	}
	writeAuthJSON(w, r, http.StatusOK, resp)
}

func credentialUnchanged(ctx context.Context, store UserStore, email, userID, hash string) bool {
	row, now, err := store.FindByEmail(ctx, email)
	if err != nil || row == nil || row.GetID() != userID {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(now), []byte(hash)) == 1
}

func (c *CorePlugin) logoutHandler() http.HandlerFunc { return c.serveLogout }

func (c *CorePlugin) serveLogout(w http.ResponseWriter, r *http.Request) {
	if rejectCrossSiteForm(w, r) || rejectDelegatedCaller(w, r) {
		return
	}
	cfg := c.mgr.Config()
	principal := GetCurrentUser(r.Context())
	revokeFailed := false
	for _, token := range sessionCookieCandidates(r, cfg.SessionCookie) {
		if !c.revokeLogoutCandidate(r, principal, token) {
			revokeFailed = true
		}
	}
	if revokeFailed {
		writeAuthError(w, r, http.StatusInternalServerError, reasonSignOutFailed)
		return
	}
	mintSessionCookie(w, cfg, "", time.Time{})
	if c.clearSiteData != "" {
		w.Header().Set("Clear-Site-Data", c.clearSiteData)
	}
	if isFormRequest(r) {
		http.Redirect(w, r, successRedirect(w, r, "/"), http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *CorePlugin) revokeLogoutCandidate(r *http.Request, principal User, token string) bool {
	sess, gerr := c.mgr.SessionStore().Get(r.Context(), token)
	if principal != nil {
		if errors.Is(gerr, ErrSessionNotFound) {
			return true
		}
		if gerr != nil {
			log.Printf("auth: logout: lookup session: %v", gerr)
			return false
		}
		if sess == nil || sess.UserID != principal.GetID() {
			return true
		}
	}
	if err := c.mgr.SessionStore().Delete(r.Context(), token); err != nil {
		log.Printf("auth: logout: revoke session: %v", err)
		return false
	}
	if gerr == nil && sess != nil {
		c.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "session.revoked",
			UserID: sess.UserID,
			Remote: remoteHost(r),
			Meta:   map[string]string{"reason": "logout"},
		})
	}
	return true
}

func (c *CorePlugin) meHandler() http.HandlerFunc { return c.serveMe }

// serveMe answers the session behind the cookie: 403 while it waits on a
// second factor, 401 when it is unknown or its account is gone.
func (c *CorePlugin) serveMe(w http.ResponseWriter, r *http.Request) {
	if rejectDelegatedCaller(w, r) {
		return
	}
	candidates := sessionCookieCandidates(r, c.mgr.Config().SessionCookie)
	if len(candidates) == 0 {
		writeAuthError(w, r, http.StatusUnauthorized, reasonNoSession)
		return
	}
	principalID := ""
	if u := GetCurrentUser(r.Context()); u != nil {
		principalID = u.GetID()
	}
	sess, waiting := firstFullSession(r.Context(), c.mgr.SessionStore(), candidates, principalID)
	if sess == nil {
		if waiting {
			writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
			return
		}
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidSession)
		return
	}

	resp := map[string]any{
		"userId":    sess.UserID,
		"expiresAt": sess.ExpiresAt,
	}

	if store := c.mgr.UserStore(); store != nil {
		user, err := store.FindByID(r.Context(), sess.UserID)
		if errors.Is(err, ErrUserNotFound) {
			writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidSession)
			return
		}
		if err != nil {
			writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
			return
		}
		resp["user"] = map[string]any{
			"id":    user.GetID(),
			"email": user.GetEmail(),
			"roles": user.GetRoles(),
		}
	}

	writeAuthJSON(w, r, http.StatusOK, resp)
}

// firstFullSession is the first cookie session not waiting on a second
// factor (scoped to principalID when non-empty); waiting reports whether
// any matching session is.
func firstFullSession(ctx context.Context, store SessionStore, tokens []string, principalID string) (sess *Session, waiting bool) {
	for _, token := range tokens {
		s, err := store.Get(ctx, token)
		if err != nil || s == nil {
			continue
		}
		if principalID != "" && s.UserID != principalID {
			continue
		}
		if s.PendingTwoFactor {
			waiting = true
			continue
		}
		return s, false
	}
	return nil, waiting
}

func (c *CorePlugin) registerHandler() http.HandlerFunc { return c.serveRegister }

// serveRegister creates the account and answers every address the same way.
func (c *CorePlugin) serveRegister(w http.ResponseWriter, r *http.Request) {
	r = asRegisterForm(r)
	if rejectCrossSiteForm(w, r) || refuseUndecodedMediaType(w, r, true) {
		return
	}
	if !guardAuthLimit(c.registerLimit, w, r) {
		return
	}
	email, password, isForm, ok := decodeAuthCredentials(w, r, c.mgr.canonicalizeEmail)
	if !ok {
		return
	}
	if email == "" || password == "" {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonCredentialsRequired)
		return
	}
	store := c.mgr.UserStore()
	if store == nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserStoreNotConfigured)
		return
	}
	if err := ValidatePasswordStrength(password); err != nil {
		refuseAuth(w, r, isForm, http.StatusBadRequest, reasonPasswordTooShort)
		return
	}
	hash, err := HashPassword(password)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonPasswordHashingFailed)
		return
	}
	user, err := store.CreateUser(r.Context(), email, hash, c.mgr.DefaultRoles())
	if !c.auditRegistration(w, r, store, email, user, err) {
		return
	}
	if isForm {
		http.Redirect(w, r, successRedirect(w, r, "/"), http.StatusSeeOther)
		return
	}
	writeAuthJSON(w, r, http.StatusAccepted, map[string]any{"accepted": true}, skipCredentialHeaders)
}

// auditRegistration records the attempt: the holder's notice and
// register.duplicate for a taken address, register.succeeded otherwise. It
// answers 500 when the store failed, and reports whether to go on.
func (c *CorePlugin) auditRegistration(w http.ResponseWriter, r *http.Request, store UserStore, email string, user User, err error) bool {
	switch {
	case err != nil && !errors.Is(err, ErrEmailTaken):
		writeAuthError(w, r, http.StatusInternalServerError, reasonRegistrationFailed)
		return false
	case err != nil:
		c.auditDuplicateRegistration(r, store, email)
	default:
		c.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "register.succeeded",
			UserID: user.GetID(),
			Email:  email,
			Remote: remoteHost(r),
		})
	}
	return true
}

// auditDuplicateRegistration names the holder of a taken address and mails them the notice.
func (c *CorePlugin) auditDuplicateRegistration(r *http.Request, store UserStore, email string) {
	ev := SecurityEvent{
		Kind:   "register.duplicate",
		Email:  email,
		Remote: remoteHost(r),
	}
	if holder, _, ferr := store.FindByEmail(r.Context(), email); ferr == nil && holder != nil {
		ev.UserID = holder.GetID()
		c.notifyRegisterDuplicate(r, email, holder.GetEmail())
	}
	c.mgr.emitSecurity(r.Context(), ev)
}

const duplicateRegisterNoticeBody = "Someone tried to create an account with this email address. " +
	"An account already exists. If this was you, sign in or reset your password; " +
	"if not, you can ignore this message."

func (c *CorePlugin) deliverRegisterDuplicateNotice(r *http.Request, holderEmail string) {
	if holderEmail == "" {
		return
	}
	sender := c.mgr.Config().RegisterEmailSender
	if sender == nil {
		return
	}
	c.notices.enqueue(r.Context(), holderEmail, scrubbedNoticeSend("core",
		"register duplicate-notice sender panicked", "register duplicate-notice send failed",
		holderEmail, sender, duplicateRegisterNoticeBody))
}

// notifyRegisterDuplicate mails holderEmail the duplicate-registration
// notice at most once per mail cooldown. The address spends the budget
// magic-link send and forgot-password spend, so no number of requesting
// IPs turns the notice into a mail flood.
func (c *CorePlugin) notifyRegisterDuplicate(r *http.Request, email, holderEmail string) {
	if c.mgr.Config().RegisterEmailSender == nil || !c.mgr.allowMailAddress(r.Context(), email) {
		return
	}
	c.deliverRegisterDuplicateNotice(r, holderEmail)
}

func writeAuthError(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase, params ...map[string]any) {
	writeAuthErrorFields(w, r, status, reason, nil, params...)
}

func refuseAuth(w http.ResponseWriter, r *http.Request, isForm bool, status int, reason i18n.Phrase) {
	if isForm {
		writeFormAuthError(w, r, status, reason)
		return
	}
	writeAuthError(w, r, status, reason)
}

func writeAuthErrorFields(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase, fields map[string]string, params ...map[string]any) {
	status = handler.ErrorStatus(status)
	body := handler.ErrorBody(status, reason.Text(requestContext(r), params...), reason.Code())
	if len(fields) > 0 {
		body["fields"] = fields
	}
	writeAuthJSON(w, r, status, body)
}

type authJSONOption uint8

const skipCredentialHeaders authJSONOption = 1

// writeAuthJSON marshals the body before sending the status and headers.
// An encoding error gets the standard 500 response.
func writeAuthJSON(w http.ResponseWriter, r *http.Request, status int, body any, options ...authJSONOption) {
	b, err := json.Marshal(body)
	if err != nil {
		slog.Warn("auth: encode response", "error", err)
		writeAuthError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if !slices.Contains(options, skipCredentialHeaders) {
		writeCredentialHeaders(w)
	}
	w.Header().Set("Content-Type", "application/json")
	//gofastr:allow(nostore) writeCredentialHeaders above sets no-store on every call but those passing skipCredentialHeaders, which all send a constant acknowledgement
	w.WriteHeader(status)
	//gofastr:allow(nostore) the same credential headers cover the body
	w.Write(append(b, '\n'))
}

func writeAuthErrorFor(w http.ResponseWriter, r *http.Request, status int, err error, frame i18n.Phrase) {
	if field, ok := errors.AsType[*tokenSpecFieldError](err); ok {
		reason, params := field.Phrased()
		writeAuthErrorFields(w, r, status, reason, map[string]string{field.field: reason.Text(requestContext(r), params)}, params)
		return
	}
	if p, ok := errors.AsType[i18n.Phrased](err); ok {
		reason, params := p.Phrased()
		writeAuthError(w, r, status, reason, params)
		return
	}
	writeAuthError(w, r, status, frame)
}

func requestContext(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}

func invalidLinkBaseURL(base string) string {
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Sprintf("does not parse (%v)", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "needs an http or https scheme"
	}
	if u.Host == "" {
		return "has no host"
	}
	return ""
}
