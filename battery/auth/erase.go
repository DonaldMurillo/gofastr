package auth

import (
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
	if t.users != "" {
		datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
			Table: t.users, IDColumn: t.fields.ID, ValueColumn: t.fields.Email,
			Canonicalize: canonicalEmailOrEmpty(mgr.config.CanonicalizeEmail),
		})
	} else if r, ok := datexport.ResolveIdentity(datexport.IdentityEmail); ok &&
		(r.Canonicalize == nil || (r.Table == "auth_users" && r.IDColumn == "id" && r.ValueColumn == "email")) {
		r.Canonicalize = canonicalEmailOrEmpty(mgr.config.CanonicalizeEmail)
		datexport.RegisterIdentityResolver(datexport.IdentityEmail, r)
	}
	if cfg := mgr.Config().LoginRateLimitPerAccount; cfg != nil {
		if rs, ok := cfg.Store.(*SQLRateLimitStore); ok {
			scope := cfg.Scope
			if scope == "" {
				scope = loginAccountScope
			}
			prefix := ratelimit.NamespaceScope(scope) + "|account:"
			for _, e := range []struct{ name, table string }{
				{"auth_login_limits", rs.table},
				{"auth_login_limit_attempts", rs.table + "_attempts"},
			} {
				datexport.RegisterEraser(datexport.DataEraser{
					Name: e.name, Source: "auth", Table: e.table, Column: "rl_key",
					Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail,
					ValuePrefix: prefix,
				})
			}
		}
	}
	if p, ok := mgr.Plugin("magic-link"); ok {
		if mp, ok := p.(*MagicLinkPlugin); ok {
			if ms, ok := mp.tokenStore.(*SQLMagicLinkTokenStore); ok {
				registerTokenEraser(ms.table, purposeMagicLink)
			}
		}
	}
	if p, ok := mgr.Plugin("email-code"); ok {
		if ep, ok := p.(*EmailCodePlugin); ok {
			if ms, ok := ep.tokenStore.(*SQLMagicLinkTokenStore); ok {
				registerTokenEraser(ms.table, purposeEmailCode)
			}
		}
	}
	if p, ok := mgr.Plugin("password-reset"); ok {
		if rp, ok := p.(*PasswordResetPlugin); ok {
			if ms, ok := rp.store.(*SQLMagicLinkTokenStore); ok {
				registerTokenEraser(ms.table, purposeReset)
			}
		}
	}
	if p, ok := mgr.Plugin("passkey"); ok {
		if pp, ok := p.(*PasskeyPlugin); ok {
			if ms, ok := pp.challenges.(*SQLMagicLinkTokenStore); ok {
				for _, p := range []tokenPurpose{purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth} {
					registerTokenEraser(ms.table, p)
				}
			}
		}
	}
	if p, ok := mgr.Plugin("email-verification"); ok {
		if vp, ok := p.(*EmailVerificationPlugin); ok {
			if ms, ok := vp.store.(*SQLMagicLinkTokenStore); ok {
				registerTokenEraser(ms.table, purposeVerify)
			}
		}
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
