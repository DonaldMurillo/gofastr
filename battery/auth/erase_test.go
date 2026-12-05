package auth

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// TestAuthErasersRegistered verifies the auth-owned tables are registered for
// data erasure when this package is imported, the erase-plane mirror of
// TestAuthExportersRegistered.
func TestAuthErasersRegistered(t *testing.T) {
	want := map[string]bool{"auth_users": false, "auth_sessions": false}
	for _, e := range datexport.AllErasers() {
		if _, ok := want[e.Name]; ok && e.Source == "auth" {
			want[e.Name] = true
			if e.Mode != datexport.EraseDelete {
				t.Errorf("%s mode = %v, want EraseDelete", e.Name, e.Mode)
			}
			if e.Column == "" {
				t.Errorf("%s has no match column", e.Name)
			}
		}
	}
	wantCol := map[string]string{"auth_sessions": "user_id", "auth_users": "id"}
	for _, e := range datexport.AllErasers() {
		if c, ok := wantCol[e.Name]; ok && e.Source == "auth" && e.Column != c {
			t.Errorf("%s column = %q, want %q", e.Name, e.Column, c)
		}
	}
	for name, saw := range want {
		if !saw {
			t.Errorf("%s eraser not registered", name)
		}
	}
}

// Every auth table that holds per-user state must be reachable by
// App.EraseUserData. A table left unregistered survives an erasure,
// 2FA secrets and OAuth links are credential material, not metadata.
func TestAuthErasersCoverCredentialTables(t *testing.T) {
	// The registry is process-global and last-writer-wins per Name: a
	// manager Init'd with differently-named stores (any test that wires
	// EntityUserStore(db, "users")) re-registers the erasers against its
	// live tables. Reset and re-pin the canonical shape before asserting.
	registerCanonicalErasers()
	want := map[string]string{
		"auth_users":        "id",
		"auth_twofa":        "user_id",
		"users_oauth_links": "user_id",
		"auth_passkeys":     "user_id",
	}
	got := map[string]string{}
	for _, e := range datexport.AllErasers() {
		if e.Source == "auth" {
			got[e.Table] = e.Column
		}
	}
	for table, col := range want {
		if got[table] != col {
			t.Errorf("auth eraser for %q: got column %q, want %q", table, got[table], col)
		}
	}
}

// magic_link_tokens is keyed by EMAIL, not user id, so a plain user-id eraser
// cannot reach it. battery/auth closes the gap declaratively: it registers an
// IdentityEmail resolver (auth_users.id → email) and a magic_link_tokens eraser
// that declares IdentityEmail. App.EraseUserData then resolves the email at
// erase time and deletes the user's outstanding tokens, so a pre-erasure magic
// link can no longer re-create the erased account.
func TestAuthErasersCoverMagicLinkTokens(t *testing.T) {
	// Same global-registry discipline as the sibling above.
	registerCanonicalErasers()
	// The email identity resolver is registered against the user table.
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if !ok {
		t.Fatal("IdentityEmail resolver not registered")
	}
	if r.Table != "auth_users" || r.IDColumn != "id" || r.ValueColumn != "email" {
		t.Errorf("IdentityEmail resolver = %+v, want {Table:auth_users, IDColumn:id, ValueColumn:email}", r)
	}

	// The magic-link token eraser declares the email identity (email column).
	var ml *datexport.DataEraser
	for _, e := range datexport.AllErasers() {
		if e.Name == "magic_link_tokens" && e.Source == "auth" {
			cp := e
			ml = &cp
		}
	}
	if ml == nil {
		t.Fatal("magic_link_tokens eraser not registered")
	}
	if ml.Table != "magic_link_tokens" || ml.Column != "email" {
		t.Errorf("magic_link_tokens = {Table:%q, Column:%q}, want {magic_link_tokens, email}", ml.Table, ml.Column)
	}
	if ml.Mode != datexport.EraseDelete {
		t.Errorf("magic_link_tokens mode = %v, want EraseDelete", ml.Mode)
	}
	if ml.Identity != datexport.IdentityEmail {
		t.Errorf("magic_link_tokens Identity = %v, want IdentityEmail", ml.Identity)
	}
	// Rows hold "magiclink:<email>"; the bare email matches none of them.
	if ml.ValuePrefix != "magiclink:" {
		t.Errorf("magic_link_tokens ValuePrefix = %q, want %q", ml.ValuePrefix, "magiclink:")
	}
}

// ─── end-to-end: the registrations actually erase every linked row ─────────
//
// Property: App.EraseUserData(userID), run against the tables the auth
// battery itself creates, removes EVERY row tied to that user — the user
// row, their sessions, their 2FA enrollment, their OAuth links, and
// their outstanding magic-link tokens (via the email identity) — while
// another user's rows in the same tables survive untouched. A table the
// registrations fail to reach keeps credential material alive after the
// "right to be forgotten" call reported success.

// newEraseE2EDB provisions the canonical auth tables with the REAL store
// constructors (the exact DDL a host runs), seeds a victim and a keeper,
// and returns the db plus both user ids.
func newEraseE2EDB(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ctx := context.Background()

	users := NewEntityUserStore(db, "auth_users")
	sessions := NewEntitySessionStore(db, "auth_sessions")
	twofa, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	if err != nil {
		t.Fatalf("NewEntityTwoFAStore: %v", err)
	}
	ensureSchemas(t, users, sessions, twofa)
	ml, err := NewSQLMagicLinkTokenStore(db)
	if err != nil {
		t.Fatalf("magic-link store: %v", err)
	}
	// The canonical OAuth link table ("users_oauth_links" is derived from
	// a user table NAMED "users"; the erase registration pins that name).
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS users_oauth_links (
		provider TEXT NOT NULL, provider_id TEXT NOT NULL, user_id TEXT NOT NULL,
		email TEXT, name TEXT, avatar_url TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (provider, provider_id))`); err != nil {
		t.Fatalf("oauth links table: %v", err)
	}

	victim := seedUser(t, users, "victim@erased.example", "hash").GetID()
	keeper := seedUser(t, users, "keeper@keep.example", "hash").GetID()
	for _, u := range []struct{ id, email, secret, code, oauthID string }{
		{victim, "victim@erased.example", "S1", "h1", "g-victim"},
		{keeper, "keeper@keep.example", "S2", "h2", "g-keeper"},
	} {
		if _, err := sessions.Create(ctx, u.id, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := twofa.SetTwoFA(ctx, u.id, &TwoFAState{Enabled: true, Secret: u.secret, BackupCodes: []string{u.code}, Verified: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO users_oauth_links (provider, provider_id, user_id, email) VALUES ('google', $1, $2, $3)`, u.oauthID, u.id, u.email); err != nil {
			t.Fatalf("seed oauth link %s: %v", u.oauthID, err)
		}
		mintPurposeTokens(t, ml, u.email, purposeMagicLink)
	}
	return db, victim, keeper
}

// eraseRig is a SQLite database with the battery's entity user and
// session stores under the documented default names "users" and
// "sessions", the wiring the erasure tests run against.
type eraseRig struct {
	db       *sql.DB
	users    *EntityUserStore
	sessions *EntitySessionStore
}

func newEraseRig(t *testing.T) *eraseRig {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return &eraseRig{db: db, users: NewEntityUserStore(db, "users"), sessions: NewEntitySessionStore(db, "sessions")}
}

// config is a manager config over the rig's user and session stores.
func (r *eraseRig) config() AuthConfig {
	return AuthConfig{
		JWTSecret:     "erase-test", // not-a-secret: test fixture
		SessionCookie: "session_id",
		SessionTTL:    time.Hour,
		UserStore:     r.users,
		SessionStore:  r.sessions,
	}
}

// erase runs App.EraseUserData for userID over the rig's database.
func (r *eraseRig) erase(t *testing.T, userID string) framework.EraseReport {
	t.Helper()
	rep, err := framework.NewApp(framework.WithDB(r.db)).EraseUserData(context.Background(), userID)
	if err != nil {
		t.Fatalf("EraseUserData: %v (report=%+v)", err, rep)
	}
	return rep
}

// initAuthManager builds a manager from cfg, installs plugins in order
// and runs Init.
func initAuthManager(t *testing.T, cfg AuthConfig, plugins ...AuthPlugin) *AuthManager {
	t.Helper()
	mgr := New(cfg)
	for _, p := range plugins {
		mgr.Use(p)
	}
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return mgr
}

// ensureSchemas creates each store's tables.
func ensureSchemas(t *testing.T, stores ...interface{ EnsureSchema(context.Context) error }) {
	t.Helper()
	for _, s := range stores {
		if err := s.EnsureSchema(context.Background()); err != nil {
			t.Fatalf("%T EnsureSchema: %v", s, err)
		}
	}
}

// mintPurposeTokens stores one live token per purpose for payload.
func mintPurposeTokens(t *testing.T, store MagicLinkTokenStore, payload string, purposes ...tokenPurpose) {
	t.Helper()
	for _, p := range purposes {
		if _, err := createPurposeToken(context.Background(), store, p, payload, time.Hour); err != nil {
			t.Fatalf("mint %s token for %q: %v", p, payload, err)
		}
	}
}

// newConfiguredPasskeys makes a passkey store and its challenge store
// under the non-canonical names "passkeys" and "passkey_challenges", so
// only the configured-store wiring reaches them, and the plugin over both.
func newConfiguredPasskeys(t *testing.T, db *sql.DB) (*SQLPasskeyStore, *SQLMagicLinkTokenStore, *PasskeyPlugin) {
	t.Helper()
	passkeys, err := NewSQLPasskeyStore(db, "passkeys")
	if err != nil {
		t.Fatalf("NewSQLPasskeyStore: %v", err)
	}
	challenges, err := NewSQLMagicLinkTokenStore(db, "passkey_challenges")
	if err != nil {
		t.Fatalf("challenge store: %v", err)
	}
	plugin := NewPasskeyPlugin(PasskeyConfig{NoAddedNotice: true,
		RPID: "example.com", Origins: []string{"https://example.com"},
		Store: passkeys, ChallengeStore: challenges, TwoFactorURL: "/2fa",
	})
	return passkeys, challenges, plugin
}

// seedAccountRows gives userID a session, a google OAuth link per
// provider id, a verified 2FA enrollment and a passkey.
func seedAccountRows(t *testing.T, users *EntityUserStore, sessions SessionStore, twofa TwoFAStore, passkeys *SQLPasskeyStore, userID string, oauthIDs ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := sessions.Create(ctx, userID, time.Hour); err != nil {
		t.Fatalf("session Create: %v", err)
	}
	for _, pid := range oauthIDs {
		if err := users.LinkOAuth(ctx, userID, "google", pid); err != nil {
			t.Fatalf("LinkOAuth %s: %v", pid, err)
		}
	}
	if err := twofa.SetTwoFA(ctx, userID, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}); err != nil {
		t.Fatalf("SetTwoFA: %v", err)
	}
	if err := passkeys.AddPasskey(ctx, PasskeyCredential{
		ID: []byte("cred-1"), UserID: userID, PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Now(),
	}, 20); err != nil {
		t.Fatalf("AddPasskey: %v", err)
	}
}

func countRows(t *testing.T, db *sql.DB, where string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM "+where, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", where, err)
	}
	return n
}

func TestAuthEraseEndToEndDeletesLinkedRows(t *testing.T) {
	// This DB provisions the canonical auth_* tables; pin the registry to
	// the canonical registrations in case an earlier test re-registered
	// them against differently-named stores (resolveEraseTables).
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	app := framework.NewApp(framework.WithDB(db))

	rep, err := app.EraseUserData(context.Background(), victim)
	if err != nil {
		t.Fatalf("EraseUserData: %v (report=%+v)", err, rep)
	}

	// Every victim-linked row must be gone…
	checks := []struct {
		table string
		where string
		args  []any
	}{
		{"auth_users", "auth_users WHERE id = $1", []any{victim}},
		{"auth_sessions", "auth_sessions WHERE user_id = $1", []any{victim}},
		{"auth_twofa", "auth_twofa WHERE user_id = $1", []any{victim}},
		{"users_oauth_links", "users_oauth_links WHERE user_id = $1", []any{victim}},
		{"magic_link_tokens", "magic_link_tokens WHERE email = $1", []any{"magiclink:victim@erased.example"}},
	}
	for _, c := range checks {
		if n := countRows(t, db, c.where, c.args...); n != 0 {
			t.Errorf("SECURITY: [erase-completeness] %s kept %d row(s) for the erased user — credential material survives a reported-successful erasure", c.table, n)
		}
	}
	// …while the keeper's rows all survive.
	keep := []struct {
		where string
		args  []any
	}{
		{"auth_users WHERE id = $1", []any{keeper}},
		{"auth_sessions WHERE user_id = $1", []any{keeper}},
		{"auth_twofa WHERE user_id = $1", []any{keeper}},
		{"users_oauth_links WHERE user_id = $1", []any{keeper}},
		{"magic_link_tokens WHERE email = $1", []any{"magiclink:keeper@keep.example"}},
	}
	for _, c := range keep {
		if n := countRows(t, db, c.where, c.args...); n != 1 {
			t.Errorf("erasure over-deleted: %q matched %d rows for the untouched keeper, want 1", c.where, n)
		}
	}
}

// Idempotent re-run: with the user row gone, the email identity cannot
// resolve, the magic-link eraser is SKIPPED (not failed), and the second
// erasure completes without error and without touching the keeper.
func TestAuthEraseIdempotentSecondRun(t *testing.T) {
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	app := framework.NewApp(framework.WithDB(db))
	ctx := context.Background()
	if _, err := app.EraseUserData(ctx, victim); err != nil {
		t.Fatalf("first erasure: %v", err)
	}
	rep, err := app.EraseUserData(ctx, victim)
	if err != nil {
		t.Fatalf("second erasure must succeed idempotently: %v (report=%+v)", err, rep)
	}
	if n := countRows(t, db, "auth_users WHERE id = $1", keeper); n != 1 {
		t.Errorf("second erasure disturbed the keeper: %d rows, want 1", n)
	}
	if n := countRows(t, db, "magic_link_tokens WHERE email = $1", "magiclink:keeper@keep.example"); n != 1 {
		t.Errorf("second erasure disturbed the keeper's magic links: %d, want 1", n)
	}
}

// Property: an erasure under the battery's documented default wiring
// (NewEntityUserStore(db,"users") + NewEntitySessionStore(db,"sessions")
// + NewEntityTwoFAStore(db,"auth_twofa") + NewSQLMagicLinkTokenStore)
// reaches every table. AuthManager.Init re-registers the erasers (and
// the IdentityEmail resolver) against the CONFIGURED stores' table
// names, so the init()-time auth_* spellings don't leave the user row,
// sessions, or magic-link tokens behind as absent-table skips.
func TestEraseCoversConfiguredStoreTables(t *testing.T) {
	rig := newEraseRig(t)
	twofaRows, err := NewEntityTwoFAStore(rig.db, "auth_twofa", testTwoFAStoreConfig())
	if err != nil {
		t.Fatalf("NewEntityTwoFAStore: %v", err)
	}
	ensureSchemas(t, rig.users, rig.sessions, twofaRows) // users also creates users_oauth_links
	magicLinks, err := NewSQLMagicLinkTokenStore(rig.db)
	if err != nil {
		t.Fatalf("NewSQLMagicLinkTokenStore: %v", err)
	}
	passkeys, challenges, passkeyPlugin := newConfiguredPasskeys(t, rig.db)

	// The manager Init is what binds the erasure registrations to the
	// configured stores' live table names (resolveEraseTables).
	initAuthManager(t, rig.config(),
		NewCorePlugin().WithTwoFactorURL("/login/2fa"),
		NewTwoFAPlugin(TwoFAConfig{Store: twofaRows}),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: magicLinks, DevMode: true, TwoFactorURL: "/login/2fa"}),
		passkeyPlugin,
	)

	// One user's worth of rows in every table.
	email := "erase-wiring@example.com"
	userID := seedUser(t, rig.users, email, "password123").GetID()
	seedAccountRows(t, rig.users, rig.sessions, twofaRows, passkeys, userID, "ew-1")
	mintPurposeTokens(t, magicLinks, email, purposeMagicLink)
	mintPurposeTokens(t, challenges, userID, purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth)

	rowsFor := func(table, col, val string) int {
		t.Helper()
		return countRows(t, rig.db, `"`+table+`" WHERE "`+col+`" = ?`, val)
	}
	tables := map[string]struct{ col, val string }{
		"users":              {"id", userID},
		"sessions":           {"user_id", userID},
		"auth_twofa":         {"user_id", userID},
		"users_oauth_links":  {"user_id", userID},
		"magic_link_tokens":  {"email", "magiclink:" + email},
		"passkeys":           {"user_id", userID},
		"passkey_challenges": {"email", "passkeyreg:" + userID},
	}
	for table, m := range tables {
		if n := rowsFor(table, m.col, m.val); n == 0 {
			t.Fatalf("setup bug: %s holds no row for the user before erasure", table)
		}
	}

	// The erasure entry point battery/auth's registrations target.
	rig.erase(t, userID)

	for table, m := range tables {
		if n := rowsFor(table, m.col, m.val); n != 0 {
			t.Errorf("%s still holds %d row(s) for the erased user under the battery's documented default wiring; the erasure must follow the configured stores' tables", table, n)
		}
	}
	for _, p := range []tokenPurpose{purposePasskeyRegisterQuiet, purposePasskeyReauth} {
		if n := rowsFor("passkey_challenges", "email", string(p)+":"+userID); n != 0 {
			t.Errorf("passkey_challenges still holds %d %s token(s) for the erased user", n, p)
		}
	}
}
