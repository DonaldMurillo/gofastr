package auth

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
)

var batteryPGLogged atomic.Bool

func resolveBatteryPG() (string, error) {
	dsn, _, err := pgtest.ResolveEnv()
	return dsn, err
}

func pgExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func dropBatteryPGSchema(t *testing.T, admin *sql.DB, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
		t.Errorf("drop test schema %s: %v", schema, err)
	}
}

func openPGForBattery(t *testing.T) *sql.DB {
	t.Helper()
	base, source, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	if !batteryPGLogged.Swap(true) {
		t.Logf("battery/auth Postgres tests using %s", source)
	}
	schema := fmt.Sprintf("battery_auth_%d", time.Now().UnixNano())
	dsn, err := pgtest.DSNWithSearchPath(base, schema)
	if err != nil {
		t.Fatalf("battery/auth: invalid TEST_POSTGRES_DSN: %v", err)
	}
	db, err := sql.Open("postgres", dsn)
	okErr(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	okErr(t, pgtest.PingRetry(db, 25, 500*time.Millisecond, 200*time.Millisecond))
	pgExec(t, db, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { dropBatteryPGSchema(t, db, schema) })
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, roles TEXT DEFAULT '["user"]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`)
	pgExec(t, db, `CREATE TABLE sessions (id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL, expires_at TIMESTAMPTZ NOT NULL, two_factor_verified BOOLEAN NOT NULL DEFAULT FALSE, pending_two_factor BOOLEAN NOT NULL DEFAULT FALSE)`)
	return db
}

func openPGMultiConn(t *testing.T) *sql.DB {
	t.Helper()
	baseDSN, err := resolveBatteryPG()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	schema := fmt.Sprintf("battery_auth_mc_%d", time.Now().UnixNano())
	pinnedDSN, err := pgtest.DSNWithSearchPath(baseDSN, schema)
	if err != nil {
		t.Fatalf("battery/auth: invalid TEST_POSTGRES_DSN: %v", err)
	}
	admin, err := sql.Open("postgres", baseDSN)
	okErr(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	okErr(t, pgtest.PingRetry(admin, 25, 500*time.Millisecond, 200*time.Millisecond))
	pgExec(t, admin, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { dropBatteryPGSchema(t, admin, schema) })
	db, err := sql.Open("postgres", pinnedDSN)
	okErr(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newPGTwoFAStore(t *testing.T, db *sql.DB) *EntityTwoFAStore {
	t.Helper()
	s, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	okErr(t, s.EnsureSchema(context.Background()))
	return s
}

func assertPGColumnType(t *testing.T, db *sql.DB, table, col, want string) {
	t.Helper()
	var typ string
	q := `SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`
	okErr(t, db.QueryRow(q, table, col).Scan(&typ))
	if typ != want {
		t.Fatalf("legacy %s.%s type = %q, want %s", table, col, typ, want)
	}
}

func slowHash(t *testing.T, code string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(code), 10)
	okErr(t, err)
	return string(h)
}

// ─── EntityUserStore & EntitySessionStore on Postgres ───────────────────────

func TestEntityUserStore_Postgres_RoundTrip(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntityUserStore(db, "users")
	hash, err := HashPassword("secret123")
	okErr(t, err)
	u, err := store.CreateUser(ctx, "alice@pg.test", hash, []string{"admin"})
	if err != nil || u.GetID() == "" {
		t.Fatalf("CreateUser = %v, %v", u, err)
	}
	got, gotHash, err := store.FindByEmail(ctx, "alice@pg.test")
	if err != nil || got.GetID() != u.GetID() || !CheckPassword("secret123", gotHash) {
		t.Fatalf("FindByEmail = %v, err=%v", got, err)
	}
	_, err = store.CreateUser(ctx, "alice@pg.test", hash, []string{"user"})
	wantIs(t, err, ErrEmailTaken)
	_, _, err = store.FindByEmail(ctx, "nobody@pg.test")
	wantIs(t, err, ErrUserNotFound)
}

func checkPGSessionTwoFAState(t *testing.T, store *EntitySessionStore, tok string, wantPending, wantVerified bool) *Session {
	t.Helper()
	s, err := store.Get(context.Background(), tok)
	okErr(t, err)
	if s.PendingTwoFactor != wantPending || s.TwoFactorVerified != wantVerified {
		t.Fatalf("2FA flags = (pending=%v, verified=%v), want (%v, %v)", s.PendingTwoFactor, s.TwoFactorVerified, wantPending, wantVerified)
	}
	return s
}

func TestEntitySessionStore_Postgres_TwoFARoundTrip(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	sess, err := store.Create(ctx, "user-pg", time.Hour)
	if err != nil || sess.Token == "" {
		t.Fatalf("Create = %v, %v", sess, err)
	}
	if loaded := checkPGSessionTwoFAState(t, store, sess.Token, false, false); loaded.CreatedAt.IsZero() || loaded.ExpiresAt.IsZero() {
		t.Fatalf("timestamps lost: created=%v expires=%v", loaded.CreatedAt, loaded.ExpiresAt)
	}
	okErr(t, store.MarkPendingTwoFactor(ctx, sess.Token))
	checkPGSessionTwoFAState(t, store, sess.Token, true, false)
	okErr(t, store.MarkTwoFactorVerified(ctx, sess.Token))
	checkPGSessionTwoFAState(t, store, sess.Token, false, true)
	okErr(t, store.Delete(ctx, sess.Token))
	_, err = store.Get(ctx, sess.Token)
	wantIs(t, err, ErrSessionNotFound)
}

func TestEntitySessionStore_Postgres_ExpiryAndCleanup(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	store.lastSweep = time.Now()
	tok, err := newSessionToken()
	okErr(t, err)
	sid, err := generateUserID()
	okErr(t, err)
	now := time.Now().UTC()
	pgExec(t, db, store.qTable("INSERT INTO %s (id, token, user_id, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)"),
		sid, tok, "user-expired", now, now.Add(-time.Hour))
	_, err = store.Get(ctx, tok)
	wantIs(t, err, ErrSessionNotFound)
	fresh, err := store.Create(ctx, "user-fresh", time.Hour)
	okErr(t, err)
	if n, err := store.Cleanup(ctx); err != nil || n != 1 {
		t.Fatalf("Cleanup = %d, %v; want 1", n, err)
	}
	_, err = store.Get(ctx, fresh.Token)
	okErr(t, err)
}

func TestUserStorePGFreshSchema(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE users`)
	store := NewEntityUserStore(db, "users")
	okErr(t, store.EnsureSchema(ctx))
	hash, _ := HashPassword("secret123")
	_, err := store.CreateUser(ctx, "fresh@pg.test", hash, []string{"admin"})
	okErr(t, err)
}

func TestUserStorePGLegacyBool(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE users`)
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, roles TEXT NOT NULL DEFAULT '["user"]', password_set INTEGER NOT NULL DEFAULT 0)`)
	store := NewEntityUserStore(db, "users")
	okErr(t, store.EnsureSchema(ctx))
	assertPGColumnType(t, db, "users", "password_set", "boolean")
	hash, _ := HashPassword("secret123")
	_, err := store.CreateUser(ctx, "legacy@pg.test", hash, []string{"user"})
	okErr(t, err)
}

func TestSessionStorePGLegacyBools(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE sessions`)
	pgExec(t, db, `CREATE TABLE sessions (id TEXT NOT NULL, token TEXT UNIQUE NOT NULL, user_id TEXT NOT NULL, created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP NOT NULL, two_factor_verified INTEGER NOT NULL DEFAULT 0, pending_two_factor INTEGER NOT NULL DEFAULT 0)`)
	store := NewEntitySessionStore(db, "sessions")
	okErr(t, store.EnsureSchema(ctx))
	assertPGColumnType(t, db, "sessions", "pending_two_factor", "boolean")
	sess, err := store.Create(ctx, "legacy-user", time.Hour)
	okErr(t, err)
	okErr(t, store.MarkPendingTwoFactor(ctx, sess.Token))
}

func TestBatteryPostgresFixturesFailOnInvalidDSN(t *testing.T) {
	const child, secret = "GOFASTR_BATTERY_AUTH_INVALID_DSN_CHILD", "fake-secret-marker"
	switch os.Getenv(child) {
	case "single":
		openPGForBattery(t)
		return
	case "multi":
		openPGMultiConn(t)
		return
	}
	for _, tc := range []struct{ name, dsn string }{
		{"single", "postgres://test:" + secret + "@localhost/%"},
		{"multi", "password='" + secret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBatteryPostgresFixturesFailOnInvalidDSN$", "-test.v")
			cmd.Env = append(os.Environ(), child+"="+tc.name, "TEST_POSTGRES_DSN="+tc.dsn)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "invalid TEST_POSTGRES_DSN") || strings.Contains(string(out), secret) {
				t.Fatalf("fixture did not fail with a redacted DSN error: %v\n%s", err, out)
			}
		})
	}
}

func dsnWithStatementTimeout(t *testing.T, base, timeout string) string {
	t.Helper()
	cfg, err := pq.NewConfig(base)
	okErr(t, err)
	options := strings.TrimSpace(cfg.Options + " -c statement_timeout=" + timeout)
	if strings.HasPrefix(base, "postgres://") || strings.HasPrefix(base, "postgresql://") {
		u, err := url.Parse(base)
		okErr(t, err)
		q := u.Query()
		q.Set("options", options)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return base + " options='" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(options) + "'"
}

func TestBatteryPostgresFixturesPreserveStartupOptions(t *testing.T) {
	const child, want = "GOFASTR_PG_FIXTURE_STARTUP_OPTIONS_TEST", "13579ms"
	if os.Getenv(child) == "" {
		base, err := resolveBatteryPG()
		if err != nil {
			t.Skipf("Postgres unavailable: %v", err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBatteryPostgresFixturesPreserveStartupOptions$")
		cmd.Env = append(os.Environ(), child+"=1", "TEST_POSTGRES_DSN="+dsnWithStatementTimeout(t, base, want))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Postgres fixture startup options: %v\n%s", err, out)
		}
		return
	}
	for _, tc := range []struct {
		name string
		open func(*testing.T) *sql.DB
	}{{"single", openPGForBattery}, {"multi", openPGMultiConn}} {
		ran := false
		t.Run(tc.name, func(t *testing.T) {
			db := tc.open(t)
			ran = true
			var got string
			okErr(t, db.QueryRow("SHOW statement_timeout").Scan(&got))
			if got != want {
				t.Errorf("statement_timeout = %q, want %q", got, want)
			}
		})
		if !ran {
			t.Errorf("configured Postgres fixture %s skipped", tc.name)
		}
	}
}

type pgSwapResult struct {
	updated bool
	err     error
}

func waitForPGBlocker(t *testing.T, ctx context.Context, db *sql.DB, blocker int, result <-chan pgSwapResult) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		okErr(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			return
		}
		select {
		case got := <-result:
			t.Fatalf("swap returned before revocation committed: %+v", got)
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("swap never tried to update the locked account")
		}
	}
}

func TestEntityUserStore_Postgres_SwapRolesRejectsConcurrentWrite(t *testing.T) {
	db := openPGForBattery(t)
	db.SetMaxOpenConns(3)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pgExec(t, db, `ALTER TABLE users ALTER COLUMN roles DROP DEFAULT, ALTER COLUMN roles TYPE jsonb USING roles::jsonb`)
	pgExec(t, db, `INSERT INTO users (id, email, password_hash, roles) VALUES ('target', 'target@example.test', 'unused', '["admin","support","support"]')`)
	store, previous := NewEntityUserStore(db, "users"), []string{"support", "admin"}
	if updated, err := store.SwapRoles(ctx, "target", previous, previous); err != nil || !updated {
		t.Fatalf("swap equivalent role set = %t, %v", updated, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	okErr(t, err)
	defer tx.Rollback()
	var blocker int
	okErr(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blocker))
	_, err = tx.ExecContext(ctx, `UPDATE users SET roles = '["support"]' WHERE id = 'target'`)
	okErr(t, err)
	result := make(chan pgSwapResult, 1)
	go func() {
		u, err := store.SwapRoles(ctx, "target", previous, []string{"admin", "editor"})
		result <- pgSwapResult{u, err}
	}()
	waitForPGBlocker(t, ctx, db, blocker, result)
	okErr(t, tx.Commit())
	select {
	case got := <-result:
		if got.updated || got.err != nil {
			t.Errorf("swap after revocation = %+v, want false, nil", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if user, err := store.FindByID(ctx, "target"); err != nil || !slices.Equal(user.GetRoles(), []string{"support"}) {
		t.Errorf("roles after revocation = %v, %v; want [support]", user, err)
	}
}

// ─── EntityTwoFAStore & SQLRateLimitStore on Postgres ───────────────────────

func TestEntityTwoFA_Postgres_SelfHealIgnoresOtherSchema(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	pgExec(t, db, "CREATE SCHEMA decoy_other")
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA decoy_other CASCADE") })
	pgExec(t, db, "CREATE TABLE decoy_other.auth_twofa (user_id TEXT PRIMARY KEY, version BIGINT NOT NULL DEFAULT 0)")
	pgExec(t, db, "CREATE TABLE auth_twofa (user_id TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL DEFAULT FALSE, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified BOOLEAN NOT NULL DEFAULT FALSE)")
	s := newPGTwoFAStore(t, db)
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "alpha")}}))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("ConsumeBackupCode after self-heal: %v, %v", ok, err)
	}
}

func TestTwoFAPGLegacyBools(t *testing.T) {
	db := openPGMultiConn(t)
	pgExec(t, db, `CREATE TABLE auth_twofa (user_id TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified INTEGER NOT NULL DEFAULT 0)`)
	store := newPGTwoFAStore(t, db)
	assertPGColumnType(t, db, "auth_twofa", "enabled", "boolean")
	okErr(t, store.SetTwoFA(context.Background(), "u1", &TwoFAState{Enabled: true}))
}

func TestEntityTwoFA_Postgres_EnsureSchemaIdempotent(t *testing.T) {
	db := openPGMultiConn(t)
	s := newPGTwoFAStore(t, db)
	for range 2 {
		okErr(t, s.EnsureSchema(context.Background()))
	}
}

func TestEntityTwoFA_Postgres_RoundTripAndConsume(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	s := newPGTwoFAStore(t, db)
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got != nil {
		t.Fatalf("unenrolled = %v, %v", got, err)
	}
	state := &TwoFAState{Enabled: true, Secret: "JBSWY3DP", BackupCodes: []string{hashCode(t, "alpha"), hashCode(t, "beta")}, Verified: true}
	okErr(t, s.SetTwoFA(ctx, "u1", state))
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || !got.Enabled || !got.Verified || got.Secret != "JBSWY3DP" || len(got.BackupCodes) != 2 {
		t.Fatalf("round-trip mismatch = %+v, %v", got, err)
	}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Secret: "second", Enabled: true}))
	if got, _ := s.GetTwoFA(ctx, "u1"); got.Secret != "second" {
		t.Fatalf("upsert did not replace: %+v", got)
	}
	okErr(t, s.SetTwoFA(ctx, "u1", state))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("consume alpha = %v, %v", ok, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || ok {
		t.Fatalf("double-consume = %v, %v; want false", ok, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "u1"))
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Fatalf("after delete = %+v; want nil", got)
	}
}

func TestEntityTwoFA_Postgres_ReenrolKeepsNewCodes(t *testing.T) {
	assertTwoFAReenrolKeepsNewCodes(t, newPGTwoFAStore(t, openPGForBattery(t)))
}

func TestEntityTwoFA_Postgres_ConcurrentConsumeSingleUse(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	s := newPGTwoFAStore(t, db)
	codes := []string{slowHash(t, "pad-0"), slowHash(t, "pad-1"), slowHash(t, "shared"), slowHash(t, "other")}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: codes}))
	var wins atomic.Int32
	runConcurrent(8, func(int) {
		ok, err := s.ConsumeBackupCode(ctx, "u1", "shared")
		if err != nil {
			t.Errorf("ConsumeBackupCode: %v", err)
		}
		if ok {
			wins.Add(1)
		}
	})
	if wins.Load() != 1 {
		t.Fatalf("concurrent same-code consume: %d wins, want 1", wins.Load())
	}
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || len(got.BackupCodes) != len(codes)-1 {
		t.Fatalf("remaining codes = %+v, %v", got, err)
	}
	if ok, _ := s.ConsumeBackupCode(ctx, "u1", "shared"); ok {
		t.Fatal("shared code should be spent")
	}
	if ok, _ := s.ConsumeBackupCode(ctx, "u1", "other"); !ok {
		t.Fatal("untouched code should still be consumable")
	}
}

func TestEntityTwoFA_Postgres_ConcurrentDistinctCodesAllSucceed(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	s := newPGTwoFAStore(t, db)
	const n = 8
	codes, hashes := make([]string, n), make([]string, n)
	for i := range n {
		codes[i] = fmt.Sprintf("code-%d", i)
		hashes[i] = hashCode(t, codes[i])
	}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: hashes}))
	var got atomic.Int32
	runConcurrent(n, func(i int) {
		ok, err := s.ConsumeBackupCode(ctx, "u1", codes[i])
		if err != nil {
			t.Errorf("ConsumeBackupCode(%s): %v", codes[i], err)
		}
		if ok {
			got.Add(1)
		}
	})
	if got.Load() != n {
		t.Fatalf("all %d distinct valid codes must consume; only %d did", n, got.Load())
	}
	if st, _ := s.GetTwoFA(ctx, "u1"); len(st.BackupCodes) != 0 {
		t.Fatalf("all codes should be spent; %d remain", len(st.BackupCodes))
	}
}

func TestSQLRateLimit_Postgres_BlockAndShare(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	s := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, s.EnsureSchema(ctx))
	cfg := rlTestConfig()
	for range cfg.MaxAttempts {
		wantRLAllow(t, s, "login_ip|1.2.3.4", cfg)
	}
	if retry := wantRLBlock(t, s, "login_ip|1.2.3.4", cfg); retry <= 0 {
		t.Fatalf("over-budget retry = %v, want > 0", retry)
	}
	wantRLAllow(t, s, "twofa|1.2.3.4", cfg)
}

func TestPGMultiConnDropsSchemaAfterPoolCloses(t *testing.T) {
	base, err := resolveBatteryPG()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	admin, err := sql.Open("postgres", base)
	okErr(t, err)
	defer admin.Close()
	var schema string
	defer func() {
		if schema != "" {
			_, _ = admin.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(schema) + " CASCADE")
		}
	}()
	if !t.Run("close scoped pool", func(t *testing.T) {
		db := openPGMultiConn(t)
		var current string
		okErr(t, db.QueryRow("SELECT current_schema()").Scan(&current))
		if !strings.HasPrefix(current, "battery_auth_mc_") {
			t.Fatalf("expected disposable auth schema, got %q", current)
		}
		schema = current
		okErr(t, db.Close())
	}) {
		return
	}
	if schema == "" {
		t.Fatal("configured Postgres fixture skipped")
	}
	var exists bool
	okErr(t, admin.QueryRow("SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)", schema).Scan(&exists))
	if exists {
		t.Errorf("schema %s survived cleanup after scoped pool closed", schema)
	}
}
