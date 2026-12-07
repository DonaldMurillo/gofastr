package auth

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
)

var _ framework.DeployShapeChecker = (*AuthManager)(nil)

// memoryStoreHolder is an auth plugin that can keep its state in process
// memory. memoryStores names each such store, and works before Init.
type memoryStoreHolder interface {
	memoryStores() []string
}

// CheckDeployShape refuses in-memory auth stores when more than one replica
// serves, even with AllowInMemoryStores, which acknowledges a single-node
// deployment only. On a host that scales to zero it warns that they are
// lost at each stop.
func (m *AuthManager) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if m.onWorker() {
		return nil
	}
	stores := m.memoryStores()
	if len(stores) == 0 {
		return nil
	}
	list := strings.Join(stores, ", ")
	var out []framework.DeployFinding
	if s.Replicas > 1 {
		out = append(out, framework.DeployFinding{
			Refuse:  true,
			Problem: fmt.Sprintf("auth keeps %s in memory, so each of the %d replicas sees only its own: a user signed in, enrolled or sent a link on one replica is unknown on the others.", list, s.Replicas),
			Fix:     "Give each a durable store (auth.NewEntitySessionStore, auth.NewEntityTwoFAStore, auth.NewSQLPasskeyStore, auth.NewSQLMagicLinkTokenStore), and drop AllowInMemoryStores.",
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
		if h, ok := m.plugins[name].(memoryStoreHolder); ok {
			out = append(out, h.memoryStores()...)
		}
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
