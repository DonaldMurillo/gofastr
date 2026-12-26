package auth

import (
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

var _ framework.DeployShapeChecker = (*AuthManager)(nil)

// rateLimiterHolder is an auth plugin that limits attempts.
type rateLimiterHolder interface {
	rateLimiters() []*RateLimiter
}

// memoryStoreHolder is an auth plugin that can keep its state in process
// memory. memoryStores names each such store, and works before Init.
type memoryStoreHolder interface {
	memoryStores() []string
}

// CheckDeployShape refuses in-memory auth stores when more than one replica
// serves, even with AllowInMemoryStores, which acknowledges a single-node
// deployment only, and warns that they are lost at each stop on a host
// that scales to zero. It warns about rate limiters that count in memory,
// and passes the question on to each plugin that checks the shape itself.
func (m *AuthManager) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if m.onWorker() {
		return nil
	}
	out := m.storeShapeFindings(s)
	out = append(out, m.limiterShapeFindings(s)...)
	for _, name := range m.order {
		out = append(out, deploy.Ask(m.plugins[name], s)...)
	}
	return out
}

func (m *AuthManager) storeShapeFindings(s framework.DeployShape) []framework.DeployFinding {
	stores := m.memoryStores()
	if len(stores) == 0 {
		return nil
	}
	list := strings.Join(stores, ", ")
	var out []framework.DeployFinding
	if s.Replicated() {
		out = append(out, framework.DeployFinding{
			Refuse:  true,
			Problem: fmt.Sprintf("auth keeps %s in memory, so each of the %d replicas sees only its own: a user signed in, enrolled or sent a link on one replica is unknown on the others.", list, s.Replicas),
			Fix:     "Give each a durable store (auth.NewEntitySessionStore, auth.NewEntityTwoFAStore, auth.NewSQLPasskeyStore, auth.NewSQLMagicLinkTokenStore, auth.NewSQLOAuthStateStore for OAuth2Config.StateStore), and drop AllowInMemoryStores.",
		})
	}
	if s.ScaleToZero {
		out = append(out, framework.DeployFinding{
			Problem: fmt.Sprintf("auth keeps %s in memory, so they are lost each time the host stops the idle app.", list),
			Fix:     "Give each a durable store, and drop AllowInMemoryStores.",
		})
	}
	return out
}

// limiterShapeFindings warns once, naming every auth rate limiter that
// counts in memory.
func (m *AuthManager) limiterShapeFindings(s framework.DeployShape) []framework.DeployFinding {
	var scopes []string
	for _, rl := range m.rateLimiters() {
		if rl != nil && !rl.Shared() && !slices.Contains(scopes, rl.Scope()) {
			scopes = append(scopes, rl.Scope())
		}
	}
	if len(scopes) == 0 {
		return nil
	}
	list := strings.Join(scopes, ", ")
	fix := "Set each RateLimiterConfig.Store (AuthConfig.LoginRateLimit and the rest, and each plugin's RateLimit, VerifyRateLimit and EmailCodeConfig.AddressGuessLimit) to auth.NewSQLRateLimitStore."
	var out []framework.DeployFinding
	if s.Replicated() {
		out = append(out, framework.DeployFinding{
			Problem: fmt.Sprintf("The auth rate limiters %s count attempts in memory, so each of the %d replicas admits the full budget and a guesser gets %d times as many tries.", list, s.Replicas, s.Replicas),
			Fix:     fix,
		})
	}
	if s.ScaleToZero {
		out = append(out, framework.DeployFinding{
			Problem: "The auth rate limiters " + list + " count attempts in memory and forget them each time the host stops the idle app.",
			Fix:     fix,
		})
	}
	return out
}

// onWorker reports whether the manager's app runs as GOFASTR_ROLE=worker,
// which serves no requests and so resolves no sessions.
func (m *AuthManager) onWorker() bool {
	m.mu.RLock()
	app := m.app
	m.mu.RUnlock()
	return app != nil && app.Role() == framework.RoleWorker
}

func (m *AuthManager) memoryStores() []string {
	var out []string
	if _, ok := m.sessionStore.(*MemorySessionStore); ok {
		out = append(out, "sessions")
	}
	for _, name := range m.order {
		if oauth, ok := m.plugins[name].(*OAuth2Plugin); ok && oauth.mgr == nil {
			if _, automatic := m.UserStore().(oauthStateProvider); automatic {
				continue
			}
		}
		if h, ok := m.plugins[name].(memoryStoreHolder); ok {
			out = append(out, h.memoryStores()...)
		}
	}
	return out
}

// rateLimiters lists the plugins' limiters. The manager's per-address mail
// cooldown is left out: auth.md advises keeping it in memory, since a
// shared one lets a burst lock an address out on every replica.
func (m *AuthManager) rateLimiters() []*RateLimiter {
	var out []*RateLimiter
	for _, name := range m.order {
		if h, ok := m.plugins[name].(rateLimiterHolder); ok {
			out = append(out, h.rateLimiters()...)
		}
	}
	return out
}

func (p *CorePlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.loginLimit, p.loginLimitAccount, p.registerLimit}
}

func (p *EmailCodePlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.sendLimit, p.verifyLimit, p.challenge, p.address}
}

func (p *EmailVerificationPlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.limit, p.verifyLimit}
}

func (p *MagicLinkPlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.sendLimit, p.verifyLimit}
}

func (p *PasskeyPlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.limit, p.listLimit, p.autofillLimit}
}

func (p *PasswordResetPlugin) rateLimiters() []*RateLimiter { return []*RateLimiter{p.limit} }

func (p *TwoFAPlugin) rateLimiters() []*RateLimiter {
	return []*RateLimiter{p.challengeLimit, p.sessionGuesses}
}

// CheckDeployShape checks the replay store independently of the signing key.
func (p *OAuth2Plugin) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	out := deploy.Ask(p.stateStore, s)
	if !p.randomKey {
		return out
	}
	fix := "Set OAuth2Config.StateSecret to the same random value of 16 bytes or more on every replica."
	if s.Replicated() {
		out = append(out, framework.DeployFinding{
			Refuse:  true,
			Problem: "OAuth2Plugin signs its state with a random key of its own, so a sign-in started on one replica fails its callback on another.",
			Fix:     fix,
		})
	}
	if s.ScaleToZero {
		out = append(out, framework.DeployFinding{
			Problem: "OAuth2Plugin signs its state with a random key that a restart replaces, so a sign-in under way when the host stops the idle app fails its callback.",
			Fix:     fix,
		})
	}
	return out
}

// CheckDeployShape checks the replay database even when it differs from the app database.
func (store *SQLOAuthStateStore) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if store.dialect != migrate.DialectSQLite {
		return nil
	}
	return sqliteOAuthFindings(s, store.inMemory, "state replay records")
}

func sqliteOAuthFindings(s framework.DeployShape, inMemory bool, records string) []framework.DeployFinding {
	var out []framework.DeployFinding
	if s.Replicated() {
		out = append(out, framework.DeployFinding{Refuse: true,
			Problem: "OAuth " + records + " in SQLite cannot be shared across replicas.",
			Fix:     "Use a shared PostgreSQL store or run one replica."})
	}
	if !inMemory && s.Disk == framework.DiskEphemeral {
		out = append(out, framework.DeployFinding{Refuse: true,
			Problem: "SQLite loses OAuth " + records + " on redeploy with ephemeral disk.",
			Fix:     "Use PostgreSQL or a SQLite file on persistent storage."})
	}
	if inMemory && s.ScaleToZero {
		out = append(out, framework.DeployFinding{
			Problem: "In-memory SQLite loses OAuth " + records + " when the idle app stops.",
			Fix:     "Use PostgreSQL or a SQLite file on persistent storage."})
	}
	return out
}

func isMemoryTokenStore(s MagicLinkTokenStore) bool {
	_, ok := s.(*MemoryMagicLinkTokenStore)
	return s == nil || ok
}

func (p *TwoFAPlugin) memoryStores() []string {
	if _, ok := p.config.Store.(*MemoryTwoFAStore); ok || p.config.Store == nil {
		return []string{"2FA enrollments"}
	}
	return nil
}

func (p *PasskeyPlugin) memoryStores() []string {
	var out []string
	if _, ok := p.config.Store.(*MemoryPasskeyStore); ok || p.config.Store == nil {
		out = append(out, "passkeys")
	}
	if isMemoryTokenStore(p.config.ChallengeStore) {
		out = append(out, "passkey challenges")
	}
	return out
}

func (p *MagicLinkPlugin) memoryStores() []string {
	if isMemoryTokenStore(p.tokenStore) {
		return []string{"magic-link tokens"}
	}
	return nil
}

func (p *EmailCodePlugin) memoryStores() []string {
	if isMemoryTokenStore(p.tokenStore) {
		return []string{"email sign-in codes"}
	}
	return nil
}

func (p *EmailVerificationPlugin) memoryStores() []string {
	if isMemoryTokenStore(p.store) {
		return []string{"email verification tokens"}
	}
	return nil
}

func (p *PasswordResetPlugin) memoryStores() []string {
	if isMemoryTokenStore(p.store) {
		return []string{"password reset tokens"}
	}
	return nil
}
