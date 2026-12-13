package auth

import (
	"cmp"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
)

func init() { registerCanonicalErasers() }

func registerCanonicalErasers() {
	t := canonicalDataTables()
	registerTableErasers(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: t.users, IDColumn: t.fields.ID, ValueColumn: t.fields.Email,
		Canonicalize: canonicalEmailOrEmpty(nil),
	})
	for _, p := range append([]tokenPurpose{purposeMagicLink, purposeEmailCode}, userPurposes...) {
		registerTokenEraser("magic_link_tokens", p)
	}
}

func registerTableErasers(t authDataTables) {
	for _, e := range []struct{ name, table, column string }{
		{"auth_sessions", t.sessions, "user_id"},
		{"auth_users", t.users, t.fields.ID},
		{"auth_twofa", t.twofa, "user_id"},
		{"users_oauth_links", t.links, "user_id"},
		{"auth_passkeys", t.passkeys, "user_id"},
	} {
		if e.table != "" {
			datexport.RegisterEraser(datexport.DataEraser{
				Name: e.name, Source: "auth", Table: e.table,
				Column: e.column, Mode: datexport.EraseDelete,
			})
		}
	}
}

func resolveEraseTables(mgr *AuthManager) {
	registerMemoryStoreEraser(mgr)
	t := configuredDataTables(mgr)
	registerTableErasers(t)
	registerEmailIdentity(t, mgr.config.CanonicalizeEmail)
	registerLoginLimitErasers(mgr)
	for _, s := range tokenStorePlugins() {
		registerTokenStoreErasers(mgr, s)
	}
}

// registerEmailIdentity resolves the erased user's address from the users
// table, canonicalized as login canonicalizes it.
func registerEmailIdentity(t authDataTables, canonicalize func(string) (string, error)) {
	if t.users != "" {
		datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
			Table: t.users, IDColumn: t.fields.ID, ValueColumn: t.fields.Email,
			Canonicalize: canonicalEmailOrEmpty(canonicalize),
		})
		return
	}
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if ok && (r.Canonicalize == nil || (r.Table == "auth_users" && r.IDColumn == "id" && r.ValueColumn == "email")) {
		r.Canonicalize = canonicalEmailOrEmpty(canonicalize)
		datexport.RegisterIdentityResolver(datexport.IdentityEmail, r)
	}
}

// registerLoginLimitErasers removes a user's per-account login limit rows.
// The limiter folds a key too long or unstorable under its sha256, so each
// eraser names the key the limiter stores, in either spelling.
func registerLoginLimitErasers(mgr *AuthManager) {
	cfg := mgr.Config().LoginRateLimitPerAccount
	if cfg == nil {
		return
	}
	rs, ok := cfg.Store.(*SQLRateLimitStore)
	if !ok {
		return
	}
	scope := cmp.Or(cfg.Scope, loginAccountScope)
	for _, e := range []struct{ name, table string }{
		{"auth_login_limits", rs.table},
		{"auth_login_limit_attempts", rs.table + "_attempts"},
	} {
		datexport.RegisterEraser(datexport.DataEraser{
			Name: e.name, Source: "auth", Table: e.table, Column: "rl_key",
			Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail,
			Spell: func(email string) string { return ratelimit.StoreKey(scope, "account:"+email) },
		})
	}
}

// tokenStorePlugin is a mail-token plugin, where it keeps its tokens and
// the purposes whose rows an erasure removes.
type tokenStorePlugin struct {
	name     string
	store    func(AuthPlugin) any
	purposes []tokenPurpose
}

func tokenStorePlugins() []tokenStorePlugin {
	return []tokenStorePlugin{
		{"magic-link", typedStore(func(p *MagicLinkPlugin) any { return p.tokenStore }), []tokenPurpose{purposeMagicLink}},
		{"email-code", typedStore(func(p *EmailCodePlugin) any { return p.tokenStore }), []tokenPurpose{purposeEmailCode}},
		{"password-reset", typedStore(func(p *PasswordResetPlugin) any { return p.store }), []tokenPurpose{purposeReset}},
		{"passkey", typedStore(func(p *PasskeyPlugin) any { return p.challenges }),
			[]tokenPurpose{purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth}},
		{"email-verification", typedStore(func(p *EmailVerificationPlugin) any { return p.store }), []tokenPurpose{purposeVerify}},
	}
}

// typedStore reads the token store off a plugin of type P, and answers nil
// for a plugin of any other type registered under the name.
func typedStore[P AuthPlugin](store func(P) any) func(AuthPlugin) any {
	return func(p AuthPlugin) any {
		if typed, ok := p.(P); ok {
			return store(typed)
		}
		return nil
	}
}

// registerTokenStoreErasers registers an eraser per purpose the plugin
// keeps in SQL; a plugin missing from the manager, or one over another
// store, registers none.
func registerTokenStoreErasers(mgr *AuthManager, s tokenStorePlugin) {
	plugin, ok := mgr.Plugin(s.name)
	if !ok {
		return
	}
	store, ok := s.store(plugin).(*SQLMagicLinkTokenStore)
	if !ok {
		return
	}
	for _, p := range s.purposes {
		registerTokenEraser(store.table, p)
	}
}

func canonicalEmailOrEmpty(canonicalize func(string) (string, error)) func(string) string {
	return func(email string) string {
		c, err := canonicalizeEmailWith(canonicalize, email)
		if err != nil {
			return ""
		}
		return c
	}
}

func registerTokenEraser(table string, p tokenPurpose) {
	e := datexport.DataEraser{
		Name: "magic_link_tokens", Source: "auth", Table: table,
		Column: "email", Mode: datexport.EraseDelete,
		ValuePrefix: string(p) + ":",
	}
	if p != purposeMagicLink {
		e.Name = "magic_link_tokens_" + string(p)
	}
	if p == purposeMagicLink || p == purposeEmailCode {
		e.Identity = datexport.IdentityEmail
	}
	datexport.RegisterEraser(e)
}
