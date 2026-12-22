package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// OAuth2Token holds the token information returned by an OAuth2 provider.
type OAuth2Token struct {
	AccessToken  string
	RefreshToken string
	Expiry       time.Time
}

// OAuth2UserInfo holds the user profile fetched from an OAuth2 provider.
type OAuth2UserInfo struct {
	ID        string
	Email     string
	Name      string
	AvatarURL string
	Provider  string
	// EmailVerified reports whether the provider has VERIFIED the email.
	EmailVerified bool

	noEmailLink bool
}

// OAuth2Provider is one OAuth2 identity provider.
type OAuth2Provider interface {
	// Name returns the provider identifier (e.g. "google", "github").
	Name() string

	// AuthURL returns the URL to redirect the user to for authorisation.
	AuthURL(state string) string

	// ExchangeCode exchanges the authorisation code for an access token.
	ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error)

	// FetchUserInfo uses the access token to fetch the user's profile.
	FetchUserInfo(ctx context.Context, token string) (*OAuth2UserInfo, error)
}

// OAuth2PKCEProvider is a provider that sends an S256 PKCE challenge and verifier; the plugin prefers these methods.
type OAuth2PKCEProvider interface {
	// AuthURLWithChallenge is AuthURL plus code_challenge (S256).
	AuthURLWithChallenge(state, challenge string) string
	// ExchangeCodeWithVerifier is ExchangeCode plus code_verifier.
	ExchangeCodeWithVerifier(ctx context.Context, code, verifier string) (*OAuth2Token, error)
}

// OAuth2Config holds the configuration for the OAuth2 plugin.
type OAuth2Config struct {
	// Providers is a map of provider name → provider implementation.
	Providers map[string]OAuth2Provider

	// RedirectURL is the base redirect URL for OAuth2 callbacks.
	RedirectURL string

	// StateSecret is the HMAC key used to sign OAuth2 state tokens.
	StateSecret string

	// StateStore keeps consumed nonces across replicas and restarts. Init derives a
	// SQL store from EntityUserStore; other production user stores must supply one.
	StateStore OAuthStateStore

	// TokenStore keeps each provider's tokens at sign-in for RefreshOAuthToken; nil keeps none.
	TokenStore OAuthTokenStore

	// TwoFactorURL is the same-origin page a sign-in of a 2FA account goes to; Init requires it next to a 2FA plugin.
	TwoFactorURL string

	// CallbackRateLimit is the per-IP limit on the callback, which redeems a code at the provider with the client secret; nil means 30 a minute with a 5-minute block.
	CallbackRateLimit *RateLimiterConfig
}

// OAuth2Plugin signs users in and links accounts through registered OAuth2 providers.
type OAuth2Plugin struct {
	mgr           *AuthManager
	providers     map[string]OAuth2Provider
	stateKey      []byte
	randomKey     bool
	tokenStore    OAuthTokenStore
	twoFactorURL  string
	callbackLimit *RateLimiter
	stateStore    OAuthStateStore
	autoStore     bool

	noncesMu       sync.Mutex
	usedNonces     map[string]time.Time
	lastNonceSweep time.Time
}

const minStateSecretLen = 16

// NewOAuth2Plugin creates an OAuth2 plugin with the given configuration.
func NewOAuth2Plugin(cfg OAuth2Config) *OAuth2Plugin {
	if cfg.CallbackRateLimit == nil {
		cfg.CallbackRateLimit = &RateLimiterConfig{
			MaxAttempts:   30,
			Window:        time.Minute,
			BlockDuration: 5 * time.Minute,
		}
	}
	p := &OAuth2Plugin{
		providers:     make(map[string]OAuth2Provider),
		usedNonces:    make(map[string]time.Time),
		tokenStore:    cfg.TokenStore,
		twoFactorURL:  cfg.TwoFactorURL,
		callbackLimit: newScopedRateLimiter(*cfg.CallbackRateLimit, "oauth_callback"),
		stateStore:    cfg.StateStore,
		autoStore:     cfg.StateStore == nil,
	}

	for _, key := range slices.Sorted(maps.Keys(cfg.Providers)) {
		mustValidProviderKey(key)
	}
	maps.Copy(p.providers, cfg.Providers)

	if cfg.StateSecret != "" {
		if len(cfg.StateSecret) < minStateSecretLen {
			panic(fmt.Sprintf(
				"oauth2: StateSecret must be at least %d bytes: state tokens are offline-brute-forceable from any redirect URL. Pass a real secret (openssl rand -base64 24) or leave it empty to mint a random per-process key",
				minStateSecretLen))
		}
		p.stateKey = []byte(cfg.StateSecret)
	} else {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			panic("oauth2: failed to generate state key: " + err.Error())
		}
		p.stateKey = key
		p.randomKey = true
	}

	return p
}

// Name returns the plugin identifier.
func (p *OAuth2Plugin) Name() string { return "oauth2" }

// TokenStore returns OAuth2Config.TokenStore, or nil.
func (p *OAuth2Plugin) TokenStore() OAuthTokenStore { return p.tokenStore }

func (p *OAuth2Plugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.callbackLimit}
}

// Init refuses, outside DevMode and AllowInMemoryStores, a UserStore that is not an OAuthLinker.
func (p *OAuth2Plugin) Init(mgr *AuthManager) error {
	p.mgr = mgr
	if err := checkTwoFactorURL("oauth2", "OAuth2Config.TwoFactorURL", p.twoFactorURL); err != nil {
		return err
	}
	if err := requireTwoFactorURL(mgr, "oauth2", "OAuth2Config.TwoFactorURL", p.twoFactorURL, "an OAuth sign-in", "\"/\""); err != nil {
		return err
	}
	if mgr.UserStore() == nil {
		return p.initStateStore()
	}
	if _, ok := mgr.UserStore().(OAuthLinker); !ok {
		cfg := mgr.Config()
		if !cfg.DevMode && !cfg.AllowInMemoryStores {
			return fmt.Errorf("auth: OAuth login requires a durable " +
				"(provider, provider_id) → user_id link store: the " +
				"configured UserStore does not implement OAuthLinker, so an " +
				"IdP emitting an unverified email could sign in as an " +
				"existing account. Use auth.NewEntityUserStore(...) (now a " +
				"linker) or set AuthConfig.AllowInMemoryStores: true for " +
				"local dev")
		}
		slog.Default().Warn("auth: OAuth2 plugin is running without a durable " +
			"OAuthLinker store: production must use one (e.g. " +
			"auth.NewEntityUserStore); an IdP emitting an unverified email " +
			"could otherwise sign in as an existing account")
	}
	return p.initStateStore()
}

// RegisterProvider adds provider under name, panicking on a name that is not 1-64 ASCII letters, digits, '-' or '_'.
func (p *OAuth2Plugin) RegisterProvider(name string, provider OAuth2Provider) {
	mustValidProviderKey(name)
	p.providers[name] = provider
}

const maxProviderKeyLen = 64

func validProviderKey(key string) bool {
	if key == "" || len(key) > maxProviderKeyLen {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func mustValidProviderKey(key string) {
	if !validProviderKey(key) {
		panic(fmt.Sprintf("oauth2: provider key %q must be 1-%d ASCII letters, digits, '-' or '_': it is a route segment and a field of the dot-separated state token",
			key, maxProviderKeyLen))
	}
}

func (p *OAuth2Plugin) providerKeys() []string {
	return slices.Sorted(maps.Keys(p.providers))
}

// RegisterRoutes mounts the OAuth2 auth and callback routes.
func (p *OAuth2Plugin) RegisterRoutes(r *router.Router, basePath string) {
	r = r.Group("", browserAccountOnly)
	r.Get(basePath+"/oauth/{provider}", p.redirectHandler())
	r.Get(basePath+"/oauth/{provider}/link", p.linkHandler())
	r.Get(basePath+"/oauth/{provider}/callback", p.callbackHandler())
	r.Post(basePath+"/oauth/{provider}/callback", p.formPostCallbackHandler())
}

func (p *OAuth2Plugin) formPostCallbackHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fp, ok := p.providers[router.Param(r, "provider")].(OAuth2FormPostProvider)
		if !ok || !fp.CallbackIsFormPost() {
			writeAuthError(w, r, http.StatusBadRequest, reasonUnknownOauthProvider)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
		if !parseAuthFormOrRefuse(w, r) {
			return
		}
		q := url.Values{}
		for _, k := range []string{"code", "state", "error"} {
			if v := r.PostFormValue(k); v != "" {
				q.Set(k, v)
			}
		}
		target, ok := sameOriginTarget(&http.Request{URL: &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: q.Encode()}})
		if !ok {
			writeAuthError(w, r, http.StatusBadRequest, reasonUnknownOauthProvider)
			return
		}
		writeSameSiteHop(w, r, p.mgr.config.Pages, handler.SameSiteHopTarget(r, target), oauthSignInTitle)
	}
}

const (
	oauthStateCookie    = "__Host-gofastr_oauth_state"
	oauthStateCookieDev = "gofastr_oauth_state"
)

func (p *OAuth2Plugin) stateCookieName() string {
	if p.mgr.Config().SessionSecure {
		return oauthStateCookie
	}
	return oauthStateCookieDev
}

func (p *OAuth2Plugin) bindStateToBrowser(w http.ResponseWriter, state string) {
	http.SetCookie(w, &http.Cookie{
		Name:     p.stateCookieName(),
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   p.mgr.Config().SessionSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(stateTTL / time.Second),
	})
}

func (p *OAuth2Plugin) requireBoundBrowser(w http.ResponseWriter, r *http.Request, state string) bool {
	http.SetCookie(w, &http.Cookie{
		Name:     p.stateCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   p.mgr.Config().SessionSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	c, err := r.Cookie(p.stateCookieName())
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) == 1
}

func (p *OAuth2Plugin) redirectHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		providerName := router.Param(r, "provider")
		provider, ok := p.providers[providerName]
		if !ok {
			writeAuthError(w, r, http.StatusBadRequest, reasonUnknownOauthProvider)
			return
		}

		state, err := p.generateState(providerName, "")
		if err != nil {
			writeAuthError(w, r, http.StatusInternalServerError, reasonStateGenerationFailed)
			return
		}
		p.bindStateToBrowser(w, state)

		http.Redirect(w, r, p.authURL(provider, state), http.StatusFound)
	}
}

func (p *OAuth2Plugin) linkHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		providerName := router.Param(r, "provider")
		provider, ok := p.providers[providerName]
		if !ok {
			writeAuthError(w, r, http.StatusBadRequest, reasonUnknownOauthProvider)
			return
		}
		userID, ok := p.requireSessionUserID(w, r)
		if !ok {
			return // requireSessionUserID already wrote the 401/403
		}
		state, err := p.generateState(providerName, userID)
		if err != nil {
			writeAuthError(w, r, http.StatusInternalServerError, reasonStateGenerationFailed)
			return
		}
		p.bindStateToBrowser(w, state)
		http.Redirect(w, r, p.authURL(provider, state), http.StatusFound)
	}
}

func (p *OAuth2Plugin) linkSessionHolds(r *http.Request, userID string) bool {
	sess, err := p.mgr.requestSession(r, false)
	if err != nil || sess.PendingTwoFactor || sess.UserID != userID {
		return false
	}
	if _, _, ok := p.mgr.checkSessionUser(r.Context(), sess.UserID); !ok {
		return false
	}
	passed, err := p.factorPassed(r.Context(), sess)
	return err == nil && passed
}

// factorPassed reports whether sess passed its account's second factor, or the account has none.
func (p *OAuth2Plugin) factorPassed(ctx context.Context, sess *Session) (bool, error) {
	if sess.TwoFactorVerified {
		return true, nil
	}
	on, err := p.mgr.twoFactorEnabled(ctx, sess.UserID)
	return !on, err
}

func (p *OAuth2Plugin) undoLink(ctx context.Context, store UserStore, userID, provider string) bool {
	unlinker, ok := store.(AccountUnlinker)
	if !ok {
		slog.Error("auth: a link written across a credential change cannot be undone: the user store does not implement AccountUnlinker",
			"user_hash", hashedIdentifier(userID))
		return false
	}
	undo, cancel := undoContext(ctx)
	defer cancel()
	if err := unlinker.UnlinkOAuth(undo, userID, provider); err != nil {
		slog.Error("auth: removing a link written across a credential change failed",
			"user_hash", hashedIdentifier(userID), "err", err)
		return false
	}
	return true
}

func (p *OAuth2Plugin) requireSessionUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if rejectInProcessAccountOperation(w, r) || rejectDelegatedCaller(w, r) {
		return "", false
	}
	sess, err := p.mgr.requestSession(r, false)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, reasonNoSession)
		return "", false
	}
	if sess.UserID == "" {
		writeAuthError(w, r, http.StatusUnauthorized, reasonNoSession)
		return "", false
	}
	if !p.mgr.requireSessionUser(w, r, sess.UserID) {
		return "", false
	}
	if sess.PendingTwoFactor {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return "", false
	}
	passed, err := p.factorPassed(r.Context(), sess)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reason2faLookupFailed)
		return "", false
	}
	if !passed {
		writeAuthError(w, r, http.StatusForbidden, reason2faRequired)
		return "", false
	}
	return sess.UserID, true
}

func (p *OAuth2Plugin) callbackHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !guardAuthLimit(p.callbackLimit, w, r) {
			return
		}
		providerName := router.Param(r, "provider")
		provider, ok := p.providers[providerName]
		if !ok {
			writeAuthError(w, r, http.StatusBadRequest, reasonUnknownOauthProvider)
			return
		}
		cb, ok := p.resolveCallback(w, r, providerName, provider)
		if !ok {
			return
		}
		if cb.linkUserID != "" {
			p.linkCallback(w, r, providerName, cb)
			return
		}
		p.signInCallback(w, r, providerName, cb)
	}
}

// oauthCallback is a callback that passed its state checks: the user a link is for, if any, the user store, the provider's tokens and the identity it answered.
type oauthCallback struct {
	linkUserID string
	store      UserStore
	tok        *OAuth2Token
	info       *OAuth2UserInfo
}

// resolveCallback runs the state checks, spends the code and returns the identity the provider answered.
func (p *OAuth2Plugin) resolveCallback(w http.ResponseWriter, r *http.Request, providerName string, provider OAuth2Provider) (oauthCallback, bool) {
	state := r.URL.Query().Get("state")
	if p.sameSiteHop(w, r, state, providerName) {
		return oauthCallback{}, false
	}
	if !p.requireBoundBrowser(w, r, state) {
		writeAuthError(w, r, http.StatusBadRequest, reasonOauthWrongBrowser)
		return oauthCallback{}, false
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		writeAuthError(w, r, http.StatusBadRequest, reasonMissingAuthorisationCode)
		return oauthCallback{}, false
	}
	linkUserID, ok := p.validateAndConsumeState(state, providerName)
	if !ok {
		writeAuthError(w, r, http.StatusBadRequest, reasonInvalidOrExpiredState)
		return oauthCallback{}, false
	}
	tok, err := p.exchangeCode(r.Context(), provider, code, state)
	if err != nil {
		writeAuthError(w, r, http.StatusUnauthorized, reasonCodeExchangeFailed)
		return oauthCallback{}, false
	}
	info, err := provider.FetchUserInfo(r.Context(), tok.AccessToken)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonFailedToFetchUserInfo)
		return oauthCallback{}, false
	}
	canonical, err := p.mgr.canonicalizeEmail(info.Email)
	if err != nil {
		slog.Warn("oauth email refused",
			"plugin", "oauth2", "email_hash", hashedIdentifier(info.Email), "err", err)
		writeAuthErrorFor(w, r, http.StatusBadRequest, err, reasonComposedEmail)
		return oauthCallback{}, false
	}
	info.Email = canonical
	if !emailWithinLimit(w, r, info.Email) {
		return oauthCallback{}, false
	}
	info.Provider = providerName
	store := p.mgr.UserStore()
	if store == nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserStoreNotConfigured)
		return oauthCallback{}, false
	}
	return oauthCallback{linkUserID: linkUserID, store: store, tok: tok, info: info}, true
}

// linkCallback binds the identity to the signed-in user the state names.
func (p *OAuth2Plugin) linkCallback(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback) {
	currentID, ok := p.requireSessionUserID(w, r)
	if !ok {
		return // 401/403 already written
	}
	if currentID != cb.linkUserID {
		writeAuthError(w, r, http.StatusForbidden, reasonLinkSessionMismatch)
		return
	}
	snap, err := p.mgr.snapshotCredential(r.Context(), cb.linkUserID)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
		return
	}
	linker, ok := cb.store.(OAuthLinker)
	if !ok {
		writeAuthError(w, r, http.StatusInternalServerError, reasonStoreNoLinking)
		return
	}
	if !p.bindLink(w, r, providerName, cb, linker) {
		return
	}
	p.settleLink(w, r, providerName, cb, snap)
}

// bindLink writes the link unless the identity is bound to another account.
func (p *OAuth2Plugin) bindLink(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback, linker OAuthLinker) bool {
	owner, err := linker.FindByOAuth(r.Context(), cb.info.Provider, cb.info.ID)
	switch {
	case err != nil && !errors.Is(err, ErrUserNotFound):
		writeAuthError(w, r, http.StatusInternalServerError, reasonLinkLookupFailed)
		return false
	case err == nil && owner != nil && owner.GetID() != cb.linkUserID:
		p.refuseBoundIdentity(w, r, providerName, cb)
		return false
	}
	if err := linkOAuthPreferEnriched(r.Context(), cb.store, linker, cb.linkUserID, cb.info); err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonLinkFailed)
		return false
	}
	bound, err := p.authoritativeOAuthOwner(r.Context(), linker, cb.info)
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonLinkLookupFailed)
		return false
	}
	if bound.GetID() != cb.linkUserID {
		p.refuseBoundIdentity(w, r, providerName, cb)
		return false
	}
	return true
}

func (p *OAuth2Plugin) refuseBoundIdentity(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback) {
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "oauth.refused",
		UserID: cb.linkUserID,
		Email:  cb.info.Email,
		Remote: remoteHost(r),
		Meta:   map[string]string{"provider": providerName, "reason": "provider_already_linked"},
	})
	writeAuthError(w, r, http.StatusConflict, reasonProviderLinkedElsewhere)
}

// settleLink stores the provider's tokens and keeps the link only while the session and the credential still hold.
func (p *OAuth2Plugin) settleLink(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback, snap credentialSnapshot) {
	p.saveProviderTokens(r.Context(), cb.linkUserID, providerName, cb.tok)
	if !p.linkSessionHolds(r, cb.linkUserID) || snap.moved(r.Context(), p.mgr) {
		tokensGone := p.dropProviderTokenRow(r.Context(), cb.linkUserID, providerName)
		if !p.undoLink(r.Context(), cb.store, cb.linkUserID, cb.info.Provider) || !tokensGone {
			writeAuthError(w, r, http.StatusInternalServerError, reasonLinkFailed)
			return
		}
		writeAuthError(w, r, http.StatusUnauthorized, reasonInvalidSession)
		return
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "oauth.linked",
		UserID: cb.linkUserID,
		Email:  cb.info.Email,
		Remote: remoteHost(r),
		Meta:   map[string]string{"provider": providerName, "flow": "authenticated_link"},
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

// signInCallback signs in the user the identity resolves to.
func (p *OAuth2Plugin) signInCallback(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback) {
	user, linked, err := p.resolveOAuthUser(r.Context(), cb.store, cb.info)
	if err != nil {
		p.refuseResolution(w, r, providerName, cb.info, err)
		return
	}
	cfg := p.mgr.Config()
	sess, pending, ok := p.mintOAuthSession(w, r, providerName, cb.info, user, cfg)
	if !ok {
		return
	}
	if !p.keepSessionIfLinked(w, r, providerName, cb, user, sess) {
		return
	}
	kind := "oauth.login"
	if linked {
		kind = "oauth.linked"
	}
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind: kind, UserID: user.GetID(), Email: cb.info.Email, Remote: remoteHost(r),
		Meta: map[string]string{"provider": providerName},
	})
	p.landSignIn(w, r, cfg, sess, pending)
}

// refuseResolution audits and answers an identity that resolved to no user.
func (p *OAuth2Plugin) refuseResolution(w http.ResponseWriter, r *http.Request, providerName string, info *OAuth2UserInfo, err error) {
	var collision *oauthEmailCollision
	switch {
	case errors.As(err, &collision):
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "oauth.refused",
			UserID: collision.userID,
			Email:  info.Email,
			Meta:   map[string]string{"provider": providerName, "reason": "link_conflict"},
		})
		writeAuthError(w, r, http.StatusConflict, reasonEmailTaken)
	case errors.Is(err, errOAuthNoEmail):
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "oauth.refused",
			Remote: remoteHost(r),
			Meta:   map[string]string{"provider": providerName, "reason": "no_email"},
		})
		writeAuthError(w, r, http.StatusBadRequest, reasonOauthNoEmail)
	case errors.Is(err, errNotInvited):
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind:   "oauth.refused",
			Email:  info.Email,
			Remote: remoteHost(r),
			Meta:   map[string]string{"provider": providerName, "reason": "not_invited"},
		})
		writeAuthError(w, r, http.StatusForbidden, reasonNotInvited)
	case errors.Is(err, errOAuthLookupFailed):
		writeAuthError(w, r, http.StatusInternalServerError, reasonUserLookupFailed)
	case errors.Is(err, errOAuthNoLinker):
		writeAuthError(w, r, http.StatusInternalServerError, reasonOauthNotConfigured)
	default:
		writeAuthError(w, r, http.StatusConflict, reasonCouldNotCreateUser)
	}
}

// mintOAuthSession mints the session and answers its failure, returning ok false then.
func (p *OAuth2Plugin) mintOAuthSession(w http.ResponseWriter, r *http.Request, providerName string, info *OAuth2UserInfo, user User, cfg AuthConfig) (*Session, bool, bool) {
	sess, pending, err := p.mgr.MintSession(r.Context(), user.GetID(), cfg.SessionTTL)
	if errors.Is(err, ErrTwoFactorEnforcement) {
		p.mgr.emitSecurity(r.Context(), SecurityEvent{
			Kind: "login.failed", UserID: user.GetID(), Email: info.Email, Remote: remoteHost(r),
			Meta: map[string]string{"reason": "twofa_failclosed", "via": "oauth", "provider": providerName},
		})
		writeAuthError(w, r, http.StatusInternalServerError, reasonTwoFactorUnavailable)
		return nil, false, false
	}
	if err != nil {
		writeAuthError(w, r, http.StatusInternalServerError, reasonSessionCreateFailed)
		return nil, false, false
	}
	return sess, pending, true
}

// keepSessionIfLinked stores the provider's tokens and, when the link no longer names the user, drops the session and the tokens and answers 401.
func (p *OAuth2Plugin) keepSessionIfLinked(w http.ResponseWriter, r *http.Request, providerName string, cb oauthCallback, user User, sess *Session) bool {
	userID := user.GetID()
	p.saveProviderTokens(r.Context(), userID, providerName, cb.tok)
	if p.linkStillNames(r.Context(), cb.store, cb.info, userID) {
		return true
	}
	undo, cancel := undoContext(r.Context())
	delErr := p.mgr.SessionStore().Delete(undo, sess.Token)
	cancel()
	if delErr != nil {
		slog.Warn("auth: dropping a session minted under a removed OAuth link failed",
			"user_hash", hashedIdentifier(userID), "err", delErr)
	}
	p.dropProviderTokenRow(r.Context(), userID, providerName)
	p.mgr.emitSecurity(r.Context(), SecurityEvent{
		Kind:   "oauth.refused",
		UserID: userID,
		Email:  cb.info.Email,
		Remote: remoteHost(r),
		Meta:   map[string]string{"provider": providerName, "reason": "link_removed"},
	})
	writeAuthError(w, r, http.StatusUnauthorized, reasonOauthLinkRemoved)
	return false
}

// landSignIn sets the session cookie and sends the browser on, through a same-site hop when it arrived cross-site.
func (p *OAuth2Plugin) landSignIn(w http.ResponseWriter, r *http.Request, cfg AuthConfig, sess *Session, pending bool) {
	mintSessionCookie(w, cfg, sess.Token, sess.ExpiresAt)

	target := "/"
	if pending {
		target = safeRedirectURL(p.twoFactorURL)
	}
	if handler.NeedsSameSiteHop(r) {
		writeSameSiteHop(w, r, p.mgr.config.Pages, target, oauthSignInTitle)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (p *OAuth2Plugin) sameSiteHop(w http.ResponseWriter, r *http.Request, state, providerName string) bool {
	if !handler.NeedsSameSiteHop(r) {
		return false
	}
	if _, err := p.mgr.requestSession(r, false); err == nil {
		return false
	}
	c, err := r.Cookie(p.stateCookieName())
	if err != nil || c.Value == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		return false
	}
	userID, nonce, expiry, ok := p.verifyState(state, providerName)
	if !ok || userID == "" {
		return false
	}
	if !p.stateUnspent(nonce) || !time.Now().Before(expiry) {
		writeAuthError(w, r, http.StatusBadRequest, reasonInvalidOrExpiredState)
		return true
	}
	target, ok := sameOriginTarget(r)
	if !ok {
		return false
	}
	writeSameSiteHop(w, r, p.mgr.config.Pages, handler.SameSiteHopTarget(r, target), oauthHopTitle)
	return true
}

func sameOriginTarget(r *http.Request) (string, bool) {
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", false
	}
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	return path, true
}

var errOAuthEmailCollision = errors.New("oauth: email collision with pre-existing account")

type oauthEmailCollision struct{ userID string }

func (e *oauthEmailCollision) Error() string { return errOAuthEmailCollision.Error() }
func (e *oauthEmailCollision) Unwrap() error { return errOAuthEmailCollision }

var errOAuthNoEmail = errors.New("oauth: provider asserted no email")

func (p *OAuth2Plugin) saveProviderTokens(ctx context.Context, userID, providerKey string, tok *OAuth2Token) {
	if p.tokenStore == nil || tok == nil {
		return
	}
	if err := p.tokenStore.Save(ctx, OAuthTokenRecord{
		UserID:       userID,
		Provider:     providerKey,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
	}); err != nil {
		slog.Warn("auth: storing provider tokens failed; refresh unavailable until the next sign-in",
			"plugin", "oauth2", "user_hash", hashedIdentifier(userID), "err", err)
	}
}

func (p *OAuth2Plugin) dropProviderTokenRow(ctx context.Context, userID, providerKey string) bool {
	if p.tokenStore == nil {
		return true
	}
	undo, cancel := undoContext(ctx)
	defer cancel()
	if err := p.tokenStore.Delete(undo, userID, providerKey); err != nil {
		slog.Error("auth: dropping provider tokens stored under a refused OAuth callback failed",
			"plugin", "oauth2", "user_hash", hashedIdentifier(userID), "err", err)
		return false
	}
	return true
}

func (p *OAuth2Plugin) pkceVerifier(state string) string {
	mac := hmac.New(sha256.New, p.stateKey)
	mac.Write([]byte("pkce|" + state))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (p *OAuth2Plugin) authURL(provider OAuth2Provider, state string) string {
	if pp, ok := provider.(OAuth2PKCEProvider); ok {
		return pp.AuthURLWithChallenge(state, pkceChallenge(p.pkceVerifier(state)))
	}
	return provider.AuthURL(state)
}

func (p *OAuth2Plugin) exchangeCode(ctx context.Context, provider OAuth2Provider, code, state string) (*OAuth2Token, error) {
	if pp, ok := provider.(OAuth2PKCEProvider); ok {
		return pp.ExchangeCodeWithVerifier(ctx, code, p.pkceVerifier(state))
	}
	return provider.ExchangeCode(ctx, code)
}

var errOAuthLookupFailed = errors.New("oauth: lookup failed")

var errOAuthNoLinker = errors.New("oauth: UserStore does not implement OAuthLinker")

func (p *OAuth2Plugin) resolveOAuthUser(ctx context.Context, store UserStore, info *OAuth2UserInfo) (User, bool, error) {
	linker, hasLinker := store.(OAuthLinker)
	if !hasLinker {
		return nil, false, errOAuthNoLinker
	}
	found, err := linker.FindByOAuth(ctx, info.Provider, info.ID)
	if err == nil {
		refreshLinkedUser(ctx, store, found, info)
		return found, false, nil
	}
	if !errors.Is(err, ErrUserNotFound) {
		return nil, false, fmt.Errorf("%w: FindByOAuth: %v", errOAuthLookupFailed, err)
	}
	if info.Email == "" {
		return nil, false, errOAuthNoEmail
	}

	existing, _, err := store.FindByEmail(ctx, info.Email)
	if err != nil && !errors.Is(err, ErrUserNotFound) {
		return nil, false, fmt.Errorf("%w: FindByEmail: %v", errOAuthLookupFailed, err)
	}
	if err == nil && info.noEmailLink {
		return nil, false, &oauthEmailCollision{userID: existing.GetID()}
	}
	if err == nil && info.EmailVerified {
		return p.linkExistingUser(ctx, store, linker, existing, info)
	}
	if p.mgr.Config().InviteOnly {
		return nil, false, errNotInvited
	}
	return p.createLinkedUser(ctx, store, linker, info)
}

// refreshLinkedUser copies what the provider says now onto an account it already signs in.
func refreshLinkedUser(ctx context.Context, store UserStore, found User, info *OAuth2UserInfo) {
	if refresher, ok := store.(OAuthProfileRefresher); ok {
		_ = refresher.RefreshOAuthProfile(ctx, found.GetID(), info.Provider, info.ID, OAuthAccountProfile{
			Email:     info.Email,
			Name:      info.Name,
			AvatarURL: info.AvatarURL,
		})
	}
	if info.EmailVerified && info.Email != "" && found.GetEmail() == info.Email {
		markVerifiedIfUnproven(ctx, store, found.GetID())
	}
}

// linkExistingUser adds the provider to the account that has its address, when that account has no
// password and proved the address itself.
func (p *OAuth2Plugin) linkExistingUser(ctx context.Context, store UserStore, linker OAuthLinker, existing User, info *OAuth2UserInfo) (User, bool, error) {
	hasPw := true // conservative default when PasswordChecker is absent
	if checker, ok := store.(PasswordChecker); ok {
		var err error
		if hasPw, err = checker.HasPassword(ctx, existing.GetID()); err != nil {
			return nil, false, fmt.Errorf("%w: HasPassword: %v", errOAuthLookupFailed, err)
		}
	}
	if hasPw {
		return nil, false, &oauthEmailCollision{userID: existing.GetID()}
	}
	proven := false // no checker: nothing says the address was proven
	if checker, ok := store.(EmailVerifiedChecker); ok {
		var err error
		if proven, err = checker.IsEmailVerified(ctx, existing.GetID()); err != nil {
			return nil, false, fmt.Errorf("%w: IsEmailVerified: %v", errOAuthLookupFailed, err)
		}
	}
	if !proven {
		return nil, false, &oauthEmailCollision{userID: existing.GetID()}
	}
	owner, err := p.linkAndRead(ctx, store, linker, existing.GetID(), info)
	return owner, err == nil, err
}

// createLinkedUser makes an account for an address nobody has.
func (p *OAuth2Plugin) createLinkedUser(ctx context.Context, store UserStore, linker OAuthLinker, info *OAuth2UserInfo) (User, bool, error) {
	made, err := createWithoutPassword(ctx, store, info.Email, p.mgr.DefaultRoles())
	if err != nil {
		return nil, false, err
	}
	owner, err := p.linkAndRead(ctx, store, linker, made.GetID(), info)
	if err != nil {
		return nil, false, err
	}
	if info.EmailVerified && owner.GetID() == made.GetID() {
		markVerifiedIfUnproven(ctx, store, owner.GetID())
	}
	return owner, true, nil
}

// linkAndRead links the provider to userID and returns whoever the link names, which is another
// account when two callbacks raced.
func (p *OAuth2Plugin) linkAndRead(ctx context.Context, store UserStore, linker OAuthLinker, userID string, info *OAuth2UserInfo) (User, error) {
	if err := linkOAuthPreferEnriched(ctx, store, linker, userID, info); err != nil {
		return nil, fmt.Errorf("%w: LinkOAuth: %v", errOAuthLookupFailed, err)
	}
	return p.authoritativeOAuthOwner(ctx, linker, info)
}

func markVerifiedIfUnproven(ctx context.Context, store UserStore, userID string) {
	verifier, ok := store.(EmailVerifier)
	if !ok {
		return
	}
	if checker, ok := store.(EmailVerifiedChecker); ok {
		if v, err := checker.IsEmailVerified(ctx, userID); err == nil && v {
			return
		}
	}
	if err := verifier.MarkEmailVerified(ctx, userID); err != nil {
		slog.Warn("oauth could not record a verified email",
			"plugin", "oauth2", "user_hash", hashedIdentifier(userID), "err", err)
	}
}

func (p *OAuth2Plugin) authoritativeOAuthOwner(ctx context.Context, linker OAuthLinker, info *OAuth2UserInfo) (User, error) {
	owner, err := linker.FindByOAuth(ctx, info.Provider, info.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: FindByOAuth after link: %v", errOAuthLookupFailed, err)
	}
	if owner == nil {
		return nil, fmt.Errorf("%w: link absent immediately after write", errOAuthLookupFailed)
	}
	return owner, nil
}

func (p *OAuth2Plugin) linkStillNames(ctx context.Context, store UserStore, info *OAuth2UserInfo, userID string) bool {
	linker, ok := store.(OAuthLinker)
	if !ok {
		return false
	}
	u, err := linker.FindByOAuth(ctx, info.Provider, info.ID)
	return err == nil && u != nil && u.GetID() == userID
}

func linkOAuthPreferEnriched(ctx context.Context, store UserStore, linker OAuthLinker, userID string, info *OAuth2UserInfo) error {
	if enriched, ok := store.(OAuthEnrichedLinker); ok {
		return enriched.LinkOAuthEnriched(ctx, userID, info.Provider, info.ID, OAuthAccountProfile{
			Email:     info.Email,
			Name:      info.Name,
			AvatarURL: info.AvatarURL,
		})
	}
	return linker.LinkOAuth(ctx, userID, info.Provider, info.ID)
}

const stateTTL = 10 * time.Minute

const nonceGCThreshold = 4096

const (
	nonceGCSweepInterval = time.Minute
	nonceMaxEntries      = 1 << 16
	nonceEvictBatch      = nonceMaxEntries / 16
)

func (p *OAuth2Plugin) generateState(providerName, userID string) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	nonceB64 := base64.RawURLEncoding.EncodeToString(nonce)
	expiryUnix := strconv.FormatInt(time.Now().Add(stateTTL).Unix(), 10)
	userB64 := base64.RawURLEncoding.EncodeToString([]byte(userID))
	payload := nonceB64 + "." + providerName + "." + expiryUnix + "." + userB64

	mac := hmac.New(sha256.New, p.stateKey)
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	return payload + "." + sig, nil
}

func (p *OAuth2Plugin) validateAndConsumeState(state, expectedProvider string) (userID string, ok bool) {
	userID, nonceB64, expiry, ok := p.verifyState(state, expectedProvider)
	if !ok {
		return "", false
	}

	if !p.consumeNonce(nonceB64, expiry) || !time.Now().Before(expiry) {
		return "", false
	}
	return userID, true
}

func (p *OAuth2Plugin) consumeNonce(nonce string, expiry time.Time) bool {
	if p.stateStore != nil {
		if p.cachedNonce(nonce) {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		accepted, err := p.stateStore.Consume(ctx, nonce, expiry)
		if err != nil {
			slog.Error("auth: OAuth state replay store unavailable", "err", err)
			return false
		}
		if !accepted {
			return false
		}
		p.cacheConsumedNonce(nonce, expiry)
		return true
	}
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	if _, used := p.usedNonces[nonce]; used {
		return false
	}
	p.sweepNoncesLocked()
	if len(p.usedNonces) >= nonceMaxEntries {
		return false
	}
	p.usedNonces[nonce] = expiry
	return true
}

func (p *OAuth2Plugin) sweepNoncesLocked() {
	now := time.Now()
	if len(p.usedNonces) >= nonceGCThreshold && now.Sub(p.lastNonceSweep) >= nonceGCSweepInterval {
		p.purgeExpiredNoncesLocked(now)
	}
}

func (p *OAuth2Plugin) cacheConsumedNonce(nonce string, expiry time.Time) {
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	p.sweepNoncesLocked()
	if len(p.usedNonces) >= nonceMaxEntries {
		p.evictEarliestNoncesLocked(nonceEvictBatch)
	}
	p.usedNonces[nonce] = expiry
}

func (p *OAuth2Plugin) evictEarliestNoncesLocked(n int) {
	type entry struct {
		nonce  string
		expiry time.Time
	}
	all := make([]entry, 0, len(p.usedNonces))
	for nonce, exp := range p.usedNonces {
		all = append(all, entry{nonce, exp})
	}
	slices.SortFunc(all, func(a, b entry) int {
		if c := a.expiry.Compare(b.expiry); c != 0 {
			return c
		}
		return strings.Compare(a.nonce, b.nonce)
	})
	for _, e := range all[:min(n, len(all))] {
		delete(p.usedNonces, e.nonce)
	}
}

func (p *OAuth2Plugin) cachedNonce(nonce string) bool {
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	_, spent := p.usedNonces[nonce]
	return spent
}

func (p *OAuth2Plugin) stateUnspent(nonceB64 string) bool {
	if p.cachedNonce(nonceB64) {
		return false
	}
	if p.stateStore == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	used, err := p.stateStore.Used(ctx, nonceB64)
	return err == nil && !used
}

func (p *OAuth2Plugin) verifyState(state, expectedProvider string) (userID, nonceB64 string, expiry time.Time, ok bool) {
	parts := strings.SplitN(state, ".", 5)
	if len(parts) != 5 {
		return "", "", time.Time{}, false
	}
	nonceB64 = parts[0]
	provider, expiryStr, userB64, sig := parts[1], parts[2], parts[3], parts[4]
	if provider != expectedProvider {
		return "", "", time.Time{}, false
	}

	payload := nonceB64 + "." + provider + "." + expiryStr + "." + userB64
	mac := hmac.New(sha256.New, p.stateKey)
	mac.Write([]byte(payload))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expectedSig)) {
		return "", "", time.Time{}, false
	}

	expiryUnix, err := strconv.ParseInt(expiryStr, 10, 64)
	if err != nil {
		return "", "", time.Time{}, false
	}
	expiry = time.Unix(expiryUnix, 0)
	if !time.Now().Before(expiry) {
		return "", "", time.Time{}, false
	}

	uidBytes, err := base64.RawURLEncoding.DecodeString(userB64)
	if err != nil {
		return "", "", time.Time{}, false
	}
	return string(uidBytes), nonceB64, expiry, true
}

func (p *OAuth2Plugin) purgeExpiredNoncesLocked(now time.Time) {
	for n, exp := range p.usedNonces {
		if !now.Before(exp) {
			delete(p.usedNonces, n)
		}
	}
	p.lastNonceSweep = now
}

var defaultOAuthHTTPClient = oidcNoRedirect(&http.Client{Timeout: 10 * time.Second})

// oauthProviderMaxBody caps OAuth and OIDC token, discovery and profile responses.
const oauthProviderMaxBody = 1 << 20

// Keep response structs anonymous to preserve JSON type-error messages.
type tokenBody = struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func oauthToken(body tokenBody) *OAuth2Token {
	return &OAuth2Token{
		AccessToken:  body.AccessToken,
		RefreshToken: body.RefreshToken,
		Expiry:       tokenExpiry(body.ExpiresIn),
	}
}

func postTokenRequest(ctx context.Context, client *http.Client, endpoint string, form url.Values, body any, prepare func(*http.Request), refuse func(*http.Response) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if prepare != nil {
		prepare(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return refuse(resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, oauthProviderMaxBody)).Decode(body)
}

func acceptTokenJSON(req *http.Request) {
	req.Header.Set("Accept", "application/json")
}

const maxTokenLifetime = 10 * 365 * 24 * time.Hour

func tokenExpiry(expiresIn int64) time.Time {
	switch {
	case expiresIn > int64(maxTokenLifetime/time.Second):
		return time.Now().Add(maxTokenLifetime)
	case expiresIn > 0:
		return time.Now().Add(time.Duration(expiresIn) * time.Second)
	case expiresIn < 0:
		return time.Now()
	}
	return time.Time{}
}

// GoogleProvider implements OAuth2Provider for Google's OAuth2 endpoints.
type GoogleProvider struct {
	// DisablePKCE stops sending PKCE.
	DisablePKCE bool

	clientID         string
	clientSecret     string
	redirectURL      string
	httpClient       *http.Client
	tokenEndpoint    string // override for tests; defaults to Google's URL
	userInfoEndpoint string // override for tests; defaults to Google's URL
}

// NewGoogleProvider creates a Google OAuth2 provider.
func NewGoogleProvider(clientID, clientSecret, redirectURL string) *GoogleProvider {
	return &GoogleProvider{
		clientID:         clientID,
		clientSecret:     clientSecret,
		redirectURL:      redirectURL,
		httpClient:       defaultOAuthHTTPClient,
		tokenEndpoint:    "https://oauth2.googleapis.com/token",
		userInfoEndpoint: "https://www.googleapis.com/oauth2/v2/userinfo",
	}
}

func (g *GoogleProvider) Name() string { return "google" }

func (g *GoogleProvider) AuthURL(state string) string { return g.AuthURLWithChallenge(state, "") }

// AuthURLWithChallenge implements OAuth2PKCEProvider.
func (g *GoogleProvider) AuthURLWithChallenge(state, challenge string) string {
	u, _ := url.Parse("https://accounts.google.com/o/oauth2/v2/auth")
	q := u.Query()
	q.Set("client_id", g.clientID)
	q.Set("redirect_uri", g.redirectURL)
	q.Set("response_type", "code")
	q.Set("scope", "openid email profile")
	q.Set("state", state)
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")
	setPKCEChallenge(q, challenge, g.DisablePKCE)
	u.RawQuery = q.Encode()
	return u.String()
}

func (g *GoogleProvider) ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error) {
	return g.ExchangeCodeWithVerifier(ctx, code, "")
}

// ExchangeCodeWithVerifier implements OAuth2PKCEProvider.
func (g *GoogleProvider) ExchangeCodeWithVerifier(ctx context.Context, code, verifier string) (*OAuth2Token, error) {
	data := url.Values{}
	data.Set("code", code)
	setPKCEVerifier(data, verifier, g.DisablePKCE)
	data.Set("client_id", g.clientID)
	data.Set("client_secret", g.clientSecret)
	data.Set("redirect_uri", g.redirectURL)
	data.Set("grant_type", "authorization_code")

	var body tokenBody
	err := postTokenRequest(ctx, g.httpClient, g.tokenEndpoint, data, &body, nil, func(resp *http.Response) error {
		return fmt.Errorf("google: token exchange returned %d", resp.StatusCode)
	})
	if err != nil {
		return nil, err
	}
	return oauthToken(body), nil
}

// RefreshToken exchanges a Google refresh token for a fresh access token.
func (g *GoogleProvider) RefreshToken(ctx context.Context, refreshToken string) (*OAuth2Token, error) {
	data := url.Values{}
	data.Set("refresh_token", refreshToken)
	data.Set("client_id", g.clientID)
	data.Set("client_secret", g.clientSecret)
	data.Set("grant_type", "refresh_token")

	var body tokenBody
	err := postTokenRequest(ctx, g.httpClient, g.tokenEndpoint, data, &body, nil, func(resp *http.Response) error {
		return fmt.Errorf("google: token refresh returned %d", resp.StatusCode)
	})
	if err != nil {
		return nil, err
	}
	return oauthToken(body), nil
}

func (g *GoogleProvider) FetchUserInfo(ctx context.Context, token string) (*OAuth2UserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		g.userInfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google: userinfo returned %d", resp.StatusCode)
	}

	var body struct {
		ID            string `json:"id"`
		Email         string `json:"email"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
		EmailVerified any    `json:"email_verified"`
		VerifiedEmail any    `json:"verified_email"`
	}
	//gofastr:allow(floatnum) email_verified is read as a bool or string only
	if err := json.NewDecoder(io.LimitReader(resp.Body, oauthProviderMaxBody)).Decode(&body); err != nil {
		return nil, err
	}

	// Google uses email_verified and verified_email. A true assertion in
	// either field verifies the email.
	emailVerified := emailVerifiedValue(body.EmailVerified) ||
		emailVerifiedValue(body.VerifiedEmail)

	return &OAuth2UserInfo{
		ID:            body.ID,
		Email:         body.Email,
		Name:          body.Name,
		AvatarURL:     body.Picture,
		Provider:      "google",
		EmailVerified: emailVerified,
	}, nil
}

// GitHubProvider implements OAuth2Provider for GitHub's OAuth2 endpoints.
type GitHubProvider struct {
	// DisablePKCE stops sending PKCE.
	DisablePKCE bool

	clientID         string
	clientSecret     string
	redirectURL      string
	httpClient       *http.Client
	tokenEndpoint    string // override for tests
	userInfoEndpoint string // override for tests
}

// NewGitHubProvider creates a GitHub OAuth2 provider.
func NewGitHubProvider(clientID, clientSecret, redirectURL string) *GitHubProvider {
	return &GitHubProvider{
		clientID:         clientID,
		clientSecret:     clientSecret,
		redirectURL:      redirectURL,
		httpClient:       defaultOAuthHTTPClient,
		tokenEndpoint:    "https://github.com/login/oauth/access_token",
		userInfoEndpoint: "https://api.github.com/user",
	}
}

func (g *GitHubProvider) Name() string { return "github" }

func (g *GitHubProvider) AuthURL(state string) string { return g.AuthURLWithChallenge(state, "") }

// AuthURLWithChallenge implements OAuth2PKCEProvider.
func (g *GitHubProvider) AuthURLWithChallenge(state, challenge string) string {
	u, _ := url.Parse("https://github.com/login/oauth/authorize")
	q := u.Query()
	q.Set("client_id", g.clientID)
	q.Set("redirect_uri", g.redirectURL)
	q.Set("scope", "user:email")
	q.Set("state", state)
	setPKCEChallenge(q, challenge, g.DisablePKCE)
	u.RawQuery = q.Encode()
	return u.String()
}

func (g *GitHubProvider) ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error) {
	return g.ExchangeCodeWithVerifier(ctx, code, "")
}

// ExchangeCodeWithVerifier implements OAuth2PKCEProvider.
func (g *GitHubProvider) ExchangeCodeWithVerifier(ctx context.Context, code, verifier string) (*OAuth2Token, error) {
	data := url.Values{}
	data.Set("code", code)
	setPKCEVerifier(data, verifier, g.DisablePKCE)
	data.Set("client_id", g.clientID)
	data.Set("client_secret", g.clientSecret)
	data.Set("redirect_uri", g.redirectURL)

	var body githubTokenBody
	err := postTokenRequest(ctx, g.httpClient, g.tokenEndpoint, data, &body, acceptTokenJSON, func(resp *http.Response) error {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("github: token exchange returned %d: %s", resp.StatusCode, detail)
	})
	if err != nil {
		return nil, err
	}
	if err := githubTokenRefusal("token exchange", body.Error, body.AccessToken); err != nil {
		return nil, err
	}
	return oauthToken(body.tokenBody), nil
}

// RefreshToken exchanges a GitHub refresh token for a fresh access token.
func (g *GitHubProvider) RefreshToken(ctx context.Context, refreshToken string) (*OAuth2Token, error) {
	data := url.Values{}
	data.Set("refresh_token", refreshToken)
	data.Set("client_id", g.clientID)
	data.Set("client_secret", g.clientSecret)
	data.Set("grant_type", "refresh_token")

	var body githubTokenBody
	err := postTokenRequest(ctx, g.httpClient, g.tokenEndpoint, data, &body, acceptTokenJSON, func(resp *http.Response) error {
		// Drain a bounded body and keep provider bytes out of caller logs.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("github: token refresh returned %d", resp.StatusCode)
	})
	if err != nil {
		return nil, err
	}
	if err := githubTokenRefusal("token refresh", body.Error, body.AccessToken); err != nil {
		return nil, err
	}
	return oauthToken(body.tokenBody), nil
}

type githubTokenBody = struct {
	tokenBody
	Error string `json:"error"`
}

func githubTokenRefusal(what, code, accessToken string) error {
	if code == "" && accessToken != "" {
		return nil
	}
	if code == "" {
		return fmt.Errorf("github: %s returned no access token", what)
	}
	plain := len(code) <= 64
	for i := 0; plain && i < len(code); i++ {
		c := code[i]
		plain = c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
	}
	if !plain {
		return fmt.Errorf("github: %s was refused", what)
	}
	return fmt.Errorf("github: %s was refused: %s", what, code)
}

func (g *GitHubProvider) FetchUserInfo(ctx context.Context, token string) (*OAuth2UserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		g.userInfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github: user info returned %d", resp.StatusCode)
	}

	var body struct {
		ID        int    `json:"id"`
		Login     string `json:"login"`
		Email     string `json:"email"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, oauthProviderMaxBody)).Decode(&body); err != nil {
		return nil, err
	}

	email := body.Email
	emailVerified := false
	if got, verified, err := g.fetchPrimaryEmail(ctx, token); err == nil && got != "" {
		email = got
		emailVerified = verified
	} else if email != "" {
		emailVerified = false
	}

	return &OAuth2UserInfo{
		ID:            fmt.Sprintf("%d", body.ID),
		Email:         email,
		Name:          body.Name,
		AvatarURL:     body.AvatarURL,
		Provider:      "github",
		EmailVerified: emailVerified,
	}, nil
}

func (g *GitHubProvider) fetchPrimaryEmail(ctx context.Context, token string) (string, bool, error) {
	emailsURL := g.userInfoEndpoint + "/emails"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, emailsURL, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("github: /user/emails returned %d", resp.StatusCode)
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, oauthProviderMaxBody)).Decode(&emails); err != nil {
		return "", false, err
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			return e.Email, true, nil
		}
	}
	for _, e := range emails {
		if e.Verified {
			return e.Email, true, nil
		}
	}
	return "", false, nil
}

func setPKCEChallenge(q url.Values, challenge string, disabled bool) {
	if challenge == "" || disabled {
		return
	}
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
}

func setPKCEVerifier(form url.Values, verifier string, disabled bool) {
	if verifier == "" || disabled {
		return
	}
	form.Set("code_verifier", verifier)
}

var (
	_ OAuth2PKCEProvider = (*GoogleProvider)(nil)
	_ OAuth2PKCEProvider = (*GitHubProvider)(nil)
	_ OAuth2PKCEProvider = (*OIDCProvider)(nil)
)
