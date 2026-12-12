package auth

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
)

// An erasure deletes the per-account login limiter's rows for the user:
// their key is the scope plus "account:" plus the email, so a surviving
// attempt or block row keeps the erased address. Another account's rows
// stay, and a host-set Scope is followed.
func TestEraseRemovesLoginLimitRows(t *testing.T) {
	for _, scope := range []string{"", "acct_login"} {
		t.Run("scope="+scope, func(t *testing.T) { eraseLoginLimitRows(t, scope) })
	}
}

func eraseLoginLimitRows(t *testing.T, scope string) {
	ctx := context.Background()
	rig := newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	limits := NewSQLRateLimitStore(rig.db, "login_limits")
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: limits, Scope: scope}
	mgrCfg := rig.config()
	mgrCfg.LoginRateLimitPerAccount = &cfg
	initAuthManager(t, mgrCfg, NewCorePlugin())

	const email, other = "erase-limit@example.com", "keep-limit@example.com"
	u := seedUser(t, rig.users, email, "password123")
	// The core plugin's own limiter, keyed as the login handler keys it.
	// Two attempts against MaxAttempts 1 leave an attempt row and a block.
	limiter := newScopedRateLimiter(cfg, "login_account")
	for _, e := range []string{email, email, other, other} {
		limiter.AllowContext(ctx, "account:"+e)
	}

	tables := []string{"login_limits", "login_limits_attempts"}
	for _, table := range tables {
		if loginLimitRows(t, rig.db, table, email) == 0 || loginLimitRows(t, rig.db, table, other) == 0 {
			t.Fatalf("setup bug: %s holds no row for both accounts", table)
		}
	}

	rig.erase(t, u.GetID())
	for _, table := range tables {
		if n := loginLimitRows(t, rig.db, table, email); n != 0 {
			t.Errorf("%s still holds %d row(s) keyed by the erased email", table, n)
		}
		if loginLimitRows(t, rig.db, table, other) == 0 {
			t.Errorf("%s lost another account's rows", table)
		}
	}
}

// loginLimitRows counts the rows of a login-limit table keyed by email's
// per-account key, under any scope.
func loginLimitRows(t *testing.T, db *sql.DB, table, email string) int {
	t.Helper()
	return countRows(t, db, `"`+table+`" WHERE rl_key LIKE ?`, "%account:"+email)
}

// An address long enough to fold is stored under its sha256, not as
// written: the erasers name the key the limiter stores, so those rows go
// with the rest of the erased address.
func TestEraseRemovesFoldedLoginLimit(t *testing.T) {
	ctx := context.Background()
	rig := newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	limits := NewSQLRateLimitStore(rig.db, "login_limits")
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: limits}
	mgrCfg := rig.config()
	mgrCfg.LoginRateLimitPerAccount = &cfg
	initAuthManager(t, mgrCfg, NewCorePlugin())

	email := strings.Repeat("a", 237) + "@example.com" // "account:"+email is past the limiter's key cap
	u := seedUser(t, rig.users, email, "password123")
	limiter := newScopedRateLimiter(cfg, "login_account")
	for range 2 {
		limiter.AllowContext(ctx, "account:"+email)
	}
	key := ratelimit.StoreKey("login_account", "account:"+email)
	if !strings.Contains(key, "|sha256:") {
		t.Fatalf("setup bug: the key was stored as written (%q)", key)
	}
	for _, table := range []string{"login_limits", "login_limits_attempts"} {
		if countRows(t, rig.db, `"`+table+`" WHERE rl_key = ?`, key) == 0 {
			t.Fatalf("setup bug: %s holds no row for the folded key", table)
		}
	}
	rig.erase(t, u.GetID())
	for _, table := range []string{"login_limits", "login_limits_attempts"} {
		if n := countRows(t, rig.db, `"`+table+`" WHERE rl_key = ?`, key); n != 0 {
			t.Errorf("SECURITY: %s still holds %d row(s) keyed by the erased address", table, n)
		}
	}
}
