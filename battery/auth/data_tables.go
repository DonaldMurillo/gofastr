package auth

type authDataTables struct {
	users, links, sessions, twofa, passkeys string
	fields                                  UserFieldMap
}

func canonicalDataTables() authDataTables {
	return authDataTables{
		users: "auth_users", links: "users_oauth_links", sessions: "auth_sessions",
		twofa: "auth_twofa", passkeys: "auth_passkeys", fields: DefaultUserFieldMap(),
	}
}

// configuredDataTables names the tables of mgr's SQL stores, leaving a field empty when that store keeps no table.
func configuredDataTables(mgr *AuthManager) authDataTables {
	var t authDataTables
	if us, ok := mgr.UserStore().(*EntityUserStore); ok {
		t.users, t.links, t.fields = us.table, us.oauthLinksTable(), us.fieldMap
	}
	if ss, ok := mgr.SessionStore().(*EntitySessionStore); ok {
		t.sessions = ss.table
	}
	if p, ok := mgr.Plugin("twofa"); ok {
		if tp, ok := p.(*TwoFAPlugin); ok {
			if es, ok := tp.store.(*EntityTwoFAStore); ok {
				t.twofa = es.table
			}
		}
	}
	if p, ok := mgr.Plugin("passkey"); ok {
		if pp, ok := p.(*PasskeyPlugin); ok {
			if ps, ok := pp.store.(*SQLPasskeyStore); ok {
				t.passkeys = ps.table
			}
		}
	}
	return t
}
