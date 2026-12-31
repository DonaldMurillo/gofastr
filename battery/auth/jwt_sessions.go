package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	defaultSessionClockSkew = 5 * time.Second
	defaultSessionJWKSTTL   = 5 * time.Minute

	// maxSessionToken bounds what is decoded for a visitor nobody has vouched for.
	maxSessionToken = 16 << 10
)

// ExternalSessionProvider adapts one hosted identity service. Pass its Session method to
// ExternalSessionMiddleware; the rest of the app then depends on User alone, whichever service signs people in.
type ExternalSessionProvider interface {
	// Session returns the sign-in the request's credentials prove, the zero ExternalSession when they prove
	// none, and an error only when the service cannot be asked.
	Session(r *http.Request) (ExternalSession, error)
}

// ExternalUser is the User of a hosted session, in the same shape for every service.
type ExternalUser struct {
	Provider       string // JWTSessionConfig.Provider
	Issuer         string
	Subject        string // the service's user ID, unique per issuer
	SessionID      string
	Email          string // empty unless the token carries it
	EmailVerified  bool
	OrganizationID string // the organization the person works in now
	Roles          []string
	Claims         map[string]any // every verified claim; numbers are float64
}

// GetID returns the subject.
func (u *ExternalUser) GetID() string { return u.Subject }

// GetEmail returns the email, which counts as proven only with EmailVerified.
func (u *ExternalUser) GetEmail() string { return u.Email }

// GetRoles returns the roles.
func (u *ExternalUser) GetRoles() []string { return u.Roles }

// JWTSessionConfig describes a service whose session is a JWT signed by a published key set.
// ClerkSessions and WorkOSSessions fill one in; change what differs before NewJWTSessions.
type JWTSessionConfig struct {
	// Provider names the service in ExternalUser and in logs.
	Provider string
	// Issuer is the exact iss of the tokens. Required.
	Issuer string
	// JWKSURL is where the service publishes its signing keys. Required.
	JWKSURL string
	// Audiences lists the aud values accepted. A token that names an audience is refused while this is empty.
	Audiences []string
	// AuthorizedParties lists the PartyClaim values accepted; a token without the claim is refused.
	// Audiences or AuthorizedParties is required, since a service signs tokens for all of its apps with one key set.
	AuthorizedParties []string
	// PartyClaim names the claim that says which app the token was made for (default azp).
	PartyClaim string
	// Cookies names the cookies that may hold the token.
	Cookies []string
	// Header names a header that holds the token, which wins over the cookies. Authorization takes the Bearer
	// scheme, any other header the bare token.
	Header string
	// ClockSkew is how far the two clocks may differ (default 5 seconds).
	ClockSkew time.Duration
	// JWKSCacheTTL is how long the keys are used before they are fetched again (default 5 minutes). While that fetch
	// fails, a known key, also one the service withdrew, is accepted for up to an hour more.
	JWKSCacheTTL time.Duration
	// HTTPClient replaces the default 10-second client; redirects are never followed.
	HTTPClient *http.Client
	// Logger gets the reason a token was refused, never the token, and each failed fetch of the keys (default slog.Default).
	Logger *slog.Logger
	// ReadClaims fills in email, organization and roles. By default it reads email, email_verified, org_id and roles.
	ReadClaims func(claims map[string]any, user *ExternalUser)
	// MapUser turns a verified user into the app's own, on every request and stream recheck. A nil User means
	// signed out, an error 503. Without it the ExternalUser is the user.
	MapUser func(ctx context.Context, user *ExternalUser) (User, error)

	accept func(*signedJWT) error
}

// JWTSessions is the ExternalSessionProvider for a JWTSessionConfig.
type JWTSessions struct {
	cfg  JWTSessionConfig
	log  *slog.Logger
	keys *jwksCache
}

// NewJWTSessions refuses a config that would accept a token made for someone else. It fetches nothing.
func NewJWTSessions(cfg JWTSessionConfig) (*JWTSessions, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("auth: %s sessions: %w", cmp.Or(cfg.Provider, "JWT"), err)
	}
	cfg.Audiences = slices.Clone(cfg.Audiences)
	cfg.AuthorizedParties = slices.Clone(cfg.AuthorizedParties)
	cfg.Cookies = slices.Clone(cfg.Cookies)
	cfg.Issuer = normalizeIssuer(cfg.Issuer)
	cfg.PartyClaim = cmp.Or(cfg.PartyClaim, "azp")
	cfg.ClockSkew = cmp.Or(cfg.ClockSkew, defaultSessionClockSkew)
	if cfg.ReadClaims == nil {
		cfg.ReadClaims = readStandardClaims
	}
	client := oidcNoRedirect(cmp.Or(cfg.HTTPClient, defaultOAuthHTTPClient))
	log := cmp.Or(cfg.Logger, slog.Default()).With("provider", cfg.Provider)
	return &JWTSessions{
		cfg:  cfg,
		log:  log,
		keys: &jwksCache{httpClient: client, ttl: cmp.Or(cfg.JWKSCacheTTL, defaultSessionJWKSTTL), log: log},
	}, nil
}

func (c *JWTSessionConfig) validate() error {
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	switch {
	case len(c.Audiences)+len(c.AuthorizedParties) == 0:
		return errors.New("Audiences or AuthorizedParties is required")
	case slices.ContainsFunc(c.Audiences, blank), slices.ContainsFunc(c.AuthorizedParties, blank):
		return errors.New("Audiences and AuthorizedParties must not hold an empty value")
	case c.Header == "" && len(c.Cookies) == 0:
		return errors.New("Cookies or Header is required")
	case slices.ContainsFunc(c.Cookies, blank):
		return errors.New("Cookies must not hold an empty name")
	case c.ClockSkew < 0, c.JWKSCacheTTL < 0:
		return errors.New("ClockSkew and JWKSCacheTTL must not be negative")
	}
	if err := validateOIDCEndpoint(c.Issuer, true); err != nil {
		return fmt.Errorf("Issuer: %w", err)
	}
	if err := validateOIDCEndpoint(c.JWKSURL, strings.HasPrefix(c.Issuer, "http://")); err != nil {
		return fmt.Errorf("JWKSURL: %w", err)
	}
	return nil
}

// ErrSessionTokenRefused is a token that proves no sign-in to this app.
var ErrSessionTokenRefused = errors.New("auth: session token refused")

// Verify checks a bare token, for an app that trades it for a session of its own. It asks no MapUser hook.
// An error other than ErrSessionTokenRefused means nobody can tell now, such as when the keys cannot be read.
func (s *JWTSessions) Verify(ctx context.Context, token string) (*ExternalUser, error) {
	if s == nil || s.keys == nil {
		return nil, errors.New("auth: JWTSessions must come from NewJWTSessions")
	}
	user, err := s.verify(ctx, token)
	if err != nil && !errors.Is(err, errJWKSUnread) {
		return nil, fmt.Errorf("%w: %w", ErrSessionTokenRefused, err)
	}
	return user, err
}

// Session implements ExternalSessionProvider.
func (s *JWTSessions) Session(r *http.Request) (ExternalSession, error) {
	if s == nil || s.keys == nil {
		return ExternalSession{}, errors.New("auth: JWTSessions must come from NewJWTSessions")
	}
	var unread error
	for _, token := range s.tokens(r) {
		user, err := s.Verify(r.Context(), token)
		if err == nil {
			return ExternalSession{
				ID:      user.Issuer + " " + user.SessionID,
				Resolve: func(ctx context.Context) (User, error) { return s.resolve(ctx, token) },
			}, nil
		}
		if !errors.Is(err, ErrSessionTokenRefused) {
			unread = err
		}
	}
	return ExternalSession{}, unread
}

func (s *JWTSessions) resolve(ctx context.Context, token string) (User, error) {
	user, err := s.Verify(ctx, token)
	if errors.Is(err, ErrSessionTokenRefused) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.cfg.MapUser == nil {
		return user, nil
	}
	return s.cfg.MapUser(ctx, user)
}

func (s *JWTSessions) tokens(r *http.Request) []string {
	token := ""
	if http.CanonicalHeaderKey(s.cfg.Header) == "Authorization" {
		token = extractBearerToken(r)
	} else if s.cfg.Header != "" {
		token = strings.TrimSpace(r.Header.Get(s.cfg.Header))
	}
	if token != "" {
		return []string{token}
	}
	var out []string
	for _, name := range s.cfg.Cookies {
		out = append(out, sessionCookieCandidates(r, name)...)
	}
	return out
}

func (s *JWTSessions) verify(ctx context.Context, raw string) (*ExternalUser, error) {
	token, level, err := s.check(ctx, raw)
	if err != nil {
		s.log.Log(ctx, level, "auth: external session token refused", "reason", err)
		return nil, err
	}
	user := &ExternalUser{
		Provider: s.cfg.Provider, Issuer: s.cfg.Issuer, Subject: claimString(token.claims, "sub"),
		SessionID: claimString(token.claims, "sid"), Claims: token.claims,
	}
	s.cfg.ReadClaims(token.claims, user)
	return user, nil
}

// check returns with an error the level to log it at: a warning where the operator can do something about it.
func (s *JWTSessions) check(ctx context.Context, raw string) (*signedJWT, slog.Level, error) {
	if len(raw) > maxSessionToken {
		return nil, slog.LevelDebug, errors.New("the token is too long")
	}
	token, err := parseSignedJWT(raw)
	if err != nil {
		return nil, slog.LevelDebug, err
	}
	if err := s.checkOrigin(ctx, token); errors.Is(err, errJWKSUnread) {
		return nil, slog.LevelWarn, err
	} else if err != nil {
		return nil, slog.LevelDebug, err
	}
	// The service did sign it, so the config or a sibling app is the likely cause.
	if err := s.checkRecipient(token.claims); err != nil {
		return nil, slog.LevelWarn, err
	}
	return token, slog.LevelDebug, s.checkKind(token)
}

// checkOrigin makes sure the service issued the token and it is in force. The key comes last, so an old cookie costs no fetch.
func (s *JWTSessions) checkOrigin(ctx context.Context, token *signedJWT) error {
	if err := token.readClaims(); err != nil {
		return err
	}
	if normalizeIssuer(claimString(token.claims, "iss")) != s.cfg.Issuer {
		return errors.New("iss is not Issuer")
	}
	if err := checkTokenTimes(token.claims, s.keys.clock(), s.cfg.ClockSkew); err != nil {
		return err
	}
	key, err := s.keys.requestKey(ctx, s.cfg.JWKSURL, token.header.Kid)
	if err != nil {
		return err
	}
	if err := token.verifySignature(key); err != nil {
		return err
	}
	// The key can take longer to come than the token had left.
	return checkTokenTimes(token.claims, s.keys.clock(), s.cfg.ClockSkew)
}

func (s *JWTSessions) checkRecipient(claims map[string]any) error {
	auds := toStringSlice(claims["aud"])
	ours := func(aud string) bool { return slices.Contains(s.cfg.Audiences, aud) }
	if len(s.cfg.Audiences)+len(auds) > 0 && !slices.ContainsFunc(auds, ours) {
		return errors.New("aud is not in Audiences")
	}
	if len(s.cfg.AuthorizedParties) > 0 && !slices.Contains(s.cfg.AuthorizedParties, claimString(claims, s.cfg.PartyClaim)) {
		return fmt.Errorf("%s is not in AuthorizedParties", s.cfg.PartyClaim)
	}
	return nil
}

// checkKind keeps out what the service signs besides the session of a person.
func (s *JWTSessions) checkKind(token *signedJWT) error {
	for _, claim := range []string{"sub", "sid"} {
		if strings.TrimSpace(claimString(token.claims, claim)) == "" {
			return fmt.Errorf("%s is missing", claim)
		}
	}
	if s.cfg.accept == nil {
		return nil
	}
	return s.cfg.accept(token)
}

func readStandardClaims(claims map[string]any, user *ExternalUser) {
	user.Email = claimString(claims, "email")
	user.EmailVerified = user.Email != "" && parseEmailVerified(claims, "")
	user.OrganizationID = claimString(claims, "org_id")
	user.Roles = toStringSlice(claims["roles"])
}
