package auth

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func keepEmailResolver(t *testing.T) {
	t.Helper()
	prev, had := datexport.ResolveIdentity(datexport.IdentityEmail)
	t.Cleanup(func() {
		if had {
			datexport.RegisterIdentityResolver(datexport.IdentityEmail, prev)
		} else {
			datexport.UnregisterIdentityResolver(datexport.IdentityEmail)
		}
	})
}

type wrappedUsers struct{ UserStore }

func ndjsonRows(t *testing.T, dir, name string) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name+".ndjson"))
	okErr(t, err)
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var row map[string]any
		okErr(t, json.Unmarshal(sc.Bytes(), &row))
		out = append(out, row)
	}
	okErr(t, sc.Err())
	return out
}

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

func (r *eraseRig) config() AuthConfig {
	return AuthConfig{
		JWTSecret: "erase-test", SessionCookie: "session_id", SessionTTL: time.Hour,
		UserStore: r.users, SessionStore: r.sessions,
	}
}

func (r *eraseRig) erase(t *testing.T, userID string) framework.EraseReport {
	t.Helper()
	rep, err := framework.NewApp(framework.WithDB(r.db)).EraseUserData(context.Background(), userID)
	okErr(t, err)
	return rep
}

func initAuthManager(t *testing.T, cfg AuthConfig, plugins ...AuthPlugin) *AuthManager {
	t.Helper()
	mgr := New(cfg)
	for _, p := range plugins {
		mgr.Use(p)
	}
	okErr(t, mgr.Init(nil))
	return mgr
}

func ensureSchemas(t *testing.T, stores ...interface{ EnsureSchema(context.Context) error }) {
	t.Helper()
	for _, s := range stores {
		okErr(t, s.EnsureSchema(context.Background()))
	}
}

func mintPurposeTokens(t *testing.T, store MagicLinkTokenStore, payload string, purposes ...tokenPurpose) {
	t.Helper()
	for _, p := range purposes {
		_, err := createPurposeToken(context.Background(), store, p, payload, time.Hour)
		okErr(t, err)
	}
}

func newConfiguredPasskeys(t *testing.T, db *sql.DB) (*SQLPasskeyStore, *SQLMagicLinkTokenStore, *PasskeyPlugin) {
	t.Helper()
	passkeys, err := NewSQLPasskeyStore(db, "passkeys")
	okErr(t, err)
	challenges, err := NewSQLMagicLinkTokenStore(db, "passkey_challenges")
	okErr(t, err)
	plugin := NewPasskeyPlugin(PasskeyConfig{
		NoAddedNotice: true, RPID: "example.com", Origins: []string{"https://example.com"},
		Store: passkeys, ChallengeStore: challenges, TwoFactorURL: "/2fa",
	})
	return passkeys, challenges, plugin
}

func seedAccountRows(t *testing.T, users *EntityUserStore, sessions SessionStore, twofa TwoFAStore, passkeys *SQLPasskeyStore, userID string, oauthIDs ...string) {
	t.Helper()
	ctx := context.Background()
	_, err := sessions.Create(ctx, userID, time.Hour)
	okErr(t, err)
	for _, pid := range oauthIDs {
		okErr(t, users.LinkOAuth(ctx, userID, "google", pid))
	}
	okErr(t, twofa.SetTwoFA(ctx, userID, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}))
	okErr(t, passkeys.AddPasskey(ctx, PasskeyCredential{
		ID: []byte("cred-1"), UserID: userID, PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Now(),
	}, 20))
}

func countRows(t *testing.T, db *sql.DB, where string, args ...any) int {
	t.Helper()
	var n int
	okErr(t, db.QueryRow("SELECT COUNT(*) FROM "+where, args...).Scan(&n))
	return n
}

func memoryEraser(t *testing.T, mgr *AuthManager) datexport.StoreEraser {
	t.Helper()
	for _, e := range datexport.AllStoreErasers() {
		if e.Name == mgr.memoryEraseName {
			return e
		}
	}
	t.Fatal("no in-memory store eraser registered")
	return datexport.StoreEraser{}
}

func authErasersByName() map[string]datexport.DataEraser {
	out := map[string]datexport.DataEraser{}
	for _, e := range datexport.AllErasers() {
		if e.Source == "auth" {
			out[e.Name] = e
		}
	}
	return out
}

// ─── eraser registration & SQL end-to-end erasure ───────────────────────────

func TestAuthErasersRegistered(t *testing.T) {
	got := authErasersByName()
	for name, col := range map[string]string{"auth_sessions": "user_id", "auth_users": "id"} {
		e, ok := got[name]
		if !ok {
			t.Errorf("%s eraser not registered", name)
			continue
		}
		if e.Mode != datexport.EraseDelete || e.Column != col {
			t.Errorf("%s = (mode=%v col=%q), want (EraseDelete, %q)", name, e.Mode, e.Column, col)
		}
	}
}

func TestAuthErasersCoverCredentialTables(t *testing.T) {
	registerCanonicalErasers()
	got := map[string]string{}
	for _, e := range datexport.AllErasers() {
		if e.Source == "auth" {
			got[e.Table] = e.Column
		}
	}
	for table, col := range map[string]string{
		"auth_users": "id", "auth_twofa": "user_id",
		"users_oauth_links": "user_id", "auth_passkeys": "user_id",
	} {
		if got[table] != col {
			t.Errorf("auth eraser for %q: got %q, want %q", table, got[table], col)
		}
	}
}

func TestAuthErasersCoverMagicLinkTokens(t *testing.T) {
	registerCanonicalErasers()
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if !ok || r.Table != "auth_users" || r.IDColumn != "id" || r.ValueColumn != "email" {
		t.Fatalf("IdentityEmail resolver = %+v (ok=%v)", r, ok)
	}
	ml, ok := authErasersByName()["magic_link_tokens"]
	if !ok || ml.Table != "magic_link_tokens" || ml.Column != "email" || ml.Mode != datexport.EraseDelete ||
		ml.Identity != datexport.IdentityEmail || ml.ValuePrefix != "magiclink:" {
		t.Fatalf("magic_link_tokens eraser = %+v (ok=%v)", ml, ok)
	}
}

func newEraseE2EDB(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db, ctx := sqltest.OpenMemory(t), context.Background()
	users, sessions := NewEntityUserStore(db, "auth_users"), NewEntitySessionStore(db, "auth_sessions")
	twofa, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	ensureSchemas(t, users, sessions, twofa)
	ml, err := NewSQLMagicLinkTokenStore(db)
	okErr(t, err)
	pgExec(t, db, `CREATE TABLE IF NOT EXISTS users_oauth_links (
		provider TEXT NOT NULL, provider_id TEXT NOT NULL, user_id TEXT NOT NULL,
		email TEXT, name TEXT, avatar_url TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (provider, provider_id))`)
	victim := seedUser(t, users, "victim@erased.example", "hash").GetID()
	keeper := seedUser(t, users, "keeper@keep.example", "hash").GetID()
	for _, u := range []struct{ id, email, secret, code, oauthID string }{
		{victim, "victim@erased.example", "S1", "h1", "g-victim"},
		{keeper, "keeper@keep.example", "S2", "h2", "g-keeper"},
	} {
		_, err := sessions.Create(ctx, u.id, time.Hour)
		okErr(t, err)
		okErr(t, twofa.SetTwoFA(ctx, u.id, &TwoFAState{Enabled: true, Secret: u.secret, BackupCodes: []string{u.code}, Verified: true}))
		pgExec(t, db, `INSERT INTO users_oauth_links (provider, provider_id, user_id, email) VALUES ('google', $1, $2, $3)`, u.oauthID, u.id, u.email)
		mintPurposeTokens(t, ml, u.email, purposeMagicLink)
	}
	return db, victim, keeper
}

func TestAuthEraseEndToEndDeletesLinkedRows(t *testing.T) {
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	_, err := framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), victim)
	okErr(t, err)
	for _, tc := range []struct {
		want int
		sql  string
		arg  any
	}{
		{0, "auth_users WHERE id = $1", victim}, {0, "auth_sessions WHERE user_id = $1", victim},
		{0, "auth_twofa WHERE user_id = $1", victim}, {0, "users_oauth_links WHERE user_id = $1", victim},
		{0, "magic_link_tokens WHERE email = $1", "magiclink:victim@erased.example"},
		{1, "auth_users WHERE id = $1", keeper}, {1, "auth_sessions WHERE user_id = $1", keeper},
		{1, "auth_twofa WHERE user_id = $1", keeper}, {1, "users_oauth_links WHERE user_id = $1", keeper},
		{1, "magic_link_tokens WHERE email = $1", "magiclink:keeper@keep.example"},
	} {
		if n := countRows(t, db, tc.sql, tc.arg); n != tc.want {
			t.Errorf("SECURITY: [erase-completeness] %q = %d rows, want %d", tc.sql, n, tc.want)
		}
	}
}

func TestAuthEraseIdempotentSecondRun(t *testing.T) {
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	app, ctx := framework.NewApp(framework.WithDB(db)), context.Background()
	_, err := app.EraseUserData(ctx, victim)
	okErr(t, err)
	_, err = app.EraseUserData(ctx, victim)
	okErr(t, err)
	if n := countRows(t, db, "auth_users WHERE id = $1", keeper); n != 1 {
		t.Errorf("second erasure disturbed keeper: %d rows", n)
	}
	if n := countRows(t, db, "magic_link_tokens WHERE email = $1", "magiclink:keeper@keep.example"); n != 1 {
		t.Errorf("second erasure disturbed keeper magic links: %d rows", n)
	}
}

func TestEraseCoversConfiguredStoreTables(t *testing.T) {
	rig := newEraseRig(t)
	twofaRows, err := NewEntityTwoFAStore(rig.db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	ensureSchemas(t, rig.users, rig.sessions, twofaRows)
	magicLinks, err := NewSQLMagicLinkTokenStore(rig.db)
	okErr(t, err)
	passkeys, challenges, passkeyPlugin := newConfiguredPasskeys(t, rig.db)
	initAuthManager(t, rig.config(),
		NewCorePlugin().WithTwoFactorURL("/login/2fa"),
		NewTwoFAPlugin(TwoFAConfig{Store: twofaRows}),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: magicLinks, DevMode: true, TwoFactorURL: "/login/2fa"}),
		passkeyPlugin,
	)

	email := "erase-wiring@example.com"
	userID := seedUser(t, rig.users, email, "password123").GetID()
	seedAccountRows(t, rig.users, rig.sessions, twofaRows, passkeys, userID, "ew-1")
	mintPurposeTokens(t, magicLinks, email, purposeMagicLink)
	mintPurposeTokens(t, challenges, userID, purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth)

	rowsFor := func(table, col, val string) int { return countRows(t, rig.db, `"`+table+`" WHERE "`+col+`" = ?`, val) }
	tables := map[string]struct{ col, val string }{
		"users": {"id", userID}, "sessions": {"user_id", userID}, "auth_twofa": {"user_id", userID},
		"users_oauth_links": {"user_id", userID}, "magic_link_tokens": {"email", "magiclink:" + email},
		"passkeys": {"user_id", userID}, "passkey_challenges": {"email", "passkeyreg:" + userID},
	}
	for table, m := range tables {
		if rowsFor(table, m.col, m.val) == 0 {
			t.Fatalf("setup bug: %s holds no row before erasure", table)
		}
	}
	rig.erase(t, userID)
	for table, m := range tables {
		if n := rowsFor(table, m.col, m.val); n != 0 {
			t.Errorf("%s still holds %d row(s) after erasure", table, n)
		}
	}
	for _, p := range []tokenPurpose{purposePasskeyRegisterQuiet, purposePasskeyReauth} {
		if n := rowsFor("passkey_challenges", "email", string(p)+":"+userID); n != 0 {
			t.Errorf("passkey_challenges still holds %d %s token(s)", n, p)
		}
	}
}

// ─── email-keyed & purpose-tagged token erasure ─────────────────────────────

func TestEraseReachesEmailKeyedTokensFromLegacyRow(t *testing.T) {
	for _, store := range []struct {
		name string
		open func(*testing.T, *sql.DB) MagicLinkTokenStore
	}{
		{"sql", func(t *testing.T, db *sql.DB) MagicLinkTokenStore {
			s, err := NewSQLMagicLinkTokenStore(db)
			okErr(t, err)
			return s
		}},
		{"memory", func(*testing.T, *sql.DB) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() }},
	} {
		t.Run(store.name, func(t *testing.T) { eraseEmailKeyedTokens(t, store.open) })
	}
}

func eraseEmailKeyedTokens(t *testing.T, open func(*testing.T, *sql.DB) MagicLinkTokenStore) {
	ctx, rig := context.Background(), newEraseRig(t)
	tokens := open(t, rig.db)
	cfg := rig.config()
	cfg.AllowInMemoryStores = true
	mgr := initAuthManager(t, cfg,
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: tokens, DevMode: true}),
		NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true}),
	)
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })

	victim := mintLegacyUser(t, rig, tokens, "Victim@Erase.Example", "victim@erase.example")
	mintLegacyUser(t, rig, tokens, "Keeper@Erase.Example", "keeper@erase.example")

	peeker, rep := tokens.(MagicLinkTokenPurger), rig.erase(t, victim)
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{"magiclink:victim@erase.example", 0}, {"emailcode:victim@erase.example", 0},
		{"magiclink:keeper@erase.example", 1}, {"emailcode:keeper@erase.example", 1},
	} {
		if n, _ := peeker.DeleteTokensForPayload(ctx, tc.payload); n != tc.want {
			t.Errorf("token %q: %d, want %d (report %+v)", tc.payload, n, tc.want, rep)
		}
	}
}

func mintLegacyUser(t *testing.T, rig *eraseRig, tokens MagicLinkTokenStore, stored, canonical string) string {
	t.Helper()
	u, err := rig.users.CreateUser(context.Background(), canonical, "unused-hash", []string{"user"})
	okErr(t, err)
	pgExec(t, rig.db, `UPDATE users SET email = ? WHERE id = ?`, stored, u.GetID())
	mintPurposeTokens(t, tokens, canonical, purposeMagicLink, purposeEmailCode)
	return u.GetID()
}

func TestEraseReachesTaggedTokens(t *testing.T) {
	rig := newEraseRig(t)
	links, err := NewSQLMagicLinkTokenStore(rig.db)
	okErr(t, err)
	initAuthManager(t, rig.config(),
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: links, DevMode: true}),
		NewPasswordResetPlugin(PasswordResetConfig{TokenStore: links, DevMode: true}),
		NewEmailVerificationPlugin(EmailVerificationConfig{TokenStore: links, DevMode: true}),
	)
	mint := func(email string) string {
		u, err := rig.users.CreateUser(context.Background(), email, "unused-hash", []string{"user"})
		okErr(t, err)
		mintPurposeTokens(t, links, email, purposeMagicLink)
		mintPurposeTokens(t, links, u.GetID(), purposeReset, purposeVerify)
		return u.GetID()
	}
	victim, keeper := mint("victim@erase.example"), mint("keeper@erase.example")
	rig.erase(t, victim)
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{"magiclink:victim@erase.example", 0}, {"pwreset:" + victim, 0}, {"verify:" + victim, 0},
		{"magiclink:keeper@erase.example", 1}, {"pwreset:" + keeper, 1}, {"verify:" + keeper, 1},
	} {
		if n := countRows(t, rig.db, "magic_link_tokens WHERE email = ?", tc.payload); n != tc.want {
			t.Errorf("token %q: %d rows, want %d", tc.payload, n, tc.want)
		}
	}
}

// ─── resolver & in-memory store erasure ─────────────────────────────────────

func TestInitKeepsHostEmailResolver(t *testing.T) {
	keepEmailResolver(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "members", IDColumn: "member_id", ValueColumn: "mail",
	})
	newAuthRig(t, rigUserStore(wrappedUsers{newMemoryUserStore()}), rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }))
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if !ok || r.Table != "members" || r.IDColumn != "member_id" || r.ValueColumn != "mail" {
		t.Fatalf("host resolver replaced: %+v", r)
	}
	if r.Canonicalize == nil || r.Canonicalize("Mixed@Example.com") != "mixed@example.com" {
		t.Fatal("host resolver should gain default canonicalizer when none set")
	}
}

func TestMemoryEraserCanonicalizesOnce(t *testing.T) {
	keepEmailResolver(t)
	once := func(s string) (string, error) { return "c-" + strings.ToLower(s), nil }
	tokens := NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true})))
	var calls atomic.Int32
	rig.mgr.config.CanonicalizeEmail = func(s string) (string, error) { calls.Add(1); return once(s) }
	canonical, _ := once("Ann@Example.com")
	mintPurposeTokens(t, tokens, canonical, purposeEmailCode)
	calls.Store(0)
	n, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), datexport.ErasedUser{
		ID: "u1", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: canonical},
	}, false)
	if err != nil || n != 1 || calls.Load() != 0 {
		t.Fatalf("erased=%d err=%v calls=%d; want 1, nil, 0", n, err, calls.Load())
	}
}

func TestMemoryEraserReportsUserLookupFailure(t *testing.T) {
	failing := newHookUserStore()
	failing.onFindByID = func(context.Context, string) (User, error) { return nil, errors.New("user store unreachable") }
	for name, users := range map[string]UserStore{"failing": failing, "absent": newMemoryUserStore()} {
		t.Run(name, func(t *testing.T) {
			keepEmailResolver(t)
			tokens := NewMemoryMagicLinkTokenStore()
			rig := newAuthRig(t, rigUserStore(users), rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
				rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true})))
			mintPurposeTokens(t, tokens, "bo@example.com", purposeEmailCode)
			_, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), datexport.ErasedUser{ID: "u-missing"}, false)
			if name == "failing" && err == nil {
				t.Fatal("failed user lookup must fail store erasure")
			}
			if name == "absent" && err != nil {
				t.Fatalf("absent user should not error: %v", err)
			}
		})
	}
}

func TestEmailCode_ResendKeepsChallengeOnStoreReadFailure(t *testing.T) {
	store := newHookTokenStore()
	var fail bool
	store.onPeek = func(ctx context.Context, tok string) (string, error) {
		if fail {
			return "", errors.New("token store read timed out")
		}
		return store.MemoryMagicLinkTokenStore.PeekToken(ctx, tok)
	}
	f := newEmailCodeFixture(t, emailCodeOpts{store: store, mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, code := f.send(t, "cy@example.com")
	fail = true
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "cy@example.com"}, c)
	fail = false
	wantCode(t, w, http.StatusServiceUnavailable)
	if cookieNamed(w.Result().Cookies(), f.plugin.cookieName()) != nil {
		t.Fatal("failing resend must not replace the challenge cookie")
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func seedMemoryEraseState(t *testing.T, mgr *AuthManager, twofa *TwoFAPlugin, tokens *MemoryMagicLinkTokenStore, ids, emails []string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range ids {
		_, err := mgr.SessionStore().Create(ctx, id, time.Hour)
		okErr(t, err)
		okErr(t, twofa.store.SetTwoFA(ctx, id, &TwoFAState{Secret: "S", Enabled: true}))
		mintPurposeTokens(t, tokens, id, purposeReset, purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth)
	}
	for _, email := range emails {
		mintPurposeTokens(t, tokens, email, purposeMagicLink, purposeEmailCode)
	}
}

func TestMemoryStoresReachedByErasure(t *testing.T) {
	ctx, resetTokens, twofa := context.Background(), NewMemoryMagicLinkTokenStore(), NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }), rigPlugins(
		NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa,
		NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenStore: resetTokens, EmailSender: &stubEmailSender{}}),
	))
	u, other := rig.seedUser("erase-me@example.com", "h"), rig.seedUser("keep-me@example.com", "h")
	seedMemoryEraseState(t, rig.mgr, twofa, resetTokens, []string{u.GetID(), other.GetID()}, []string{"erase-me@example.com", "keep-me@example.com"})

	eraser := memoryEraser(t, rig.mgr)
	run := func(id string, dryRun bool) int {
		n, err := eraser.EraseResolved(ctx, datexport.ErasedUser{ID: id}, dryRun)
		okErr(t, err)
		return n
	}
	if got := run(u.GetID(), true); got != 8 {
		t.Fatalf("dry run = %d, want 8", got)
	}
	if got := run(u.GetID(), false); got != 8 {
		t.Fatalf("erased = %d, want 8", got)
	}
	if got := run(u.GetID(), false); got != 0 {
		t.Errorf("re-run erased %d more", got)
	}
	if st, _ := twofa.store.GetTwoFA(ctx, u.GetID()); st != nil {
		t.Error("SECURITY: erased user's 2FA seed survives")
	}
	if got := run(other.GetID(), true); got != 8 {
		t.Errorf("other user's items = %d, want 8 untouched", got)
	}
	name := rig.mgr.memoryEraseName
	okErr(t, rig.mgr.OnStop(ctx))
	for _, e := range datexport.AllStoreErasers() {
		if e.Name == name {
			t.Errorf("store eraser %q still registered after OnStop", name)
		}
	}
}

func TestMemoryTokenStoreErasedByResolvedEmail(t *testing.T) {
	tokens := NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{TokenStore: tokens, DevMode: true})))
	for _, email := range []string{"mixed@example.com", "keep@example.com"} {
		mintPurposeTokens(t, tokens, email, purposeMagicLink, purposeEmailCode)
	}
	gone := datexport.ErasedUser{ID: "u-gone", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: "mixed@example.com"}}
	if n, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), gone, false); err != nil || n != 2 {
		t.Fatalf("erased %d, %v; want 2", n, err)
	}
	for _, p := range []tokenPurpose{purposeMagicLink, purposeEmailCode} {
		if n := countMatching(tokens.tokens, func(e *magicLinkEntry) bool { return e.email == string(p)+":keep@example.com" }); n != 1 {
			t.Errorf("another address's %s token: %d, want 1", p, n)
		}
	}
}

func TestMemoryEmailCodeStoreErased(t *testing.T) {
	ctx, codes := context.Background(), NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: codes, DevMode: true})))
	for _, email := range []string{"gone@example.com", "keep@example.com"} {
		mintPurposeTokens(t, codes, email, purposeEmailCode)
	}
	eraser := memoryEraser(t, rig.mgr)
	gone := datexport.ErasedUser{ID: "u-gone", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: "gone@example.com"}}
	if n, err := eraser.EraseResolved(ctx, gone, true); err != nil || n != 1 {
		t.Fatalf("dry run = %d, %v; want 1", n, err)
	}
	if n, err := eraser.EraseResolved(ctx, gone, false); err != nil || n != 1 {
		t.Fatalf("erased = %d, %v; want 1", n, err)
	}
	if n := countMatching(codes.tokens, func(e *magicLinkEntry) bool { return e.email == "emailcode:gone@example.com" }); n != 0 {
		t.Errorf("erased address's code survived: %d", n)
	}
	if n := countMatching(codes.tokens, func(e *magicLinkEntry) bool { return e.email == "emailcode:keep@example.com" }); n != 1 {
		t.Errorf("another address's code: %d, want 1", n)
	}
}

// ─── export registration & export/erase parity ──────────────────────────────

func TestAuthExportersRegistered(t *testing.T) {
	want := map[string]bool{"auth_users": false, "auth_sessions": false, "auth_passkeys": false}
	for _, ex := range datexport.All() {
		if _, ok := want[ex.Name]; ok && ex.Source == "auth" {
			want[ex.Name] = true
			if ex.PrimaryKey != "id" || len(ex.Columns) == 0 {
				t.Errorf("%s exporter invalid: pk=%q cols=%d", ex.Name, ex.PrimaryKey, len(ex.Columns))
			}
		}
	}
	for name, saw := range want {
		if !saw {
			t.Errorf("%s exporter not registered", name)
		}
	}
}

func TestPasskeyExportMatchesStore(t *testing.T) {
	want := strings.Split(passkeyColumns, ", ")
	for _, ex := range datexport.All() {
		if ex.Name == "auth_passkeys" && ex.Source == "auth" {
			if !slices.Equal(ex.Columns, want) {
				t.Errorf("auth_passkeys exporter columns = %v, want %v", ex.Columns, want)
			}
			return
		}
	}
	t.Fatal("auth_passkeys exporter not registered")
}

func TestAuthExportEraseParity(t *testing.T) {
	registerCanonicalErasers()
	registerCanonicalExporters()
	assertAuthExportParity(t)
	erasers := authErasersByName()
	for _, name := range []string{"auth_users", "users_oauth_links", "auth_sessions", "auth_twofa", "auth_passkeys"} {
		if erasers[name].Table != name {
			t.Errorf("canonical %s eraser reaches %q", name, erasers[name].Table)
		}
	}
}

func assertAuthExportParity(t *testing.T) {
	t.Helper()
	exporters := map[string]datexport.DataExporter{}
	for _, ex := range datexport.All() {
		if ex.Source == "auth" {
			exporters[ex.Name] = ex
		}
	}
	for _, e := range datexport.AllErasers() {
		if e.Source != "auth" || strings.HasPrefix(e.Name, "magic_link_tokens") {
			continue
		}
		ex, ok := exporters[e.Name]
		if !ok {
			t.Errorf("eraser %q (table %q) has no exporter", e.Name, e.Table)
		} else if ex.Table != e.Table {
			t.Errorf("%s: exporter dumps %q, eraser reaches %q", e.Name, ex.Table, e.Table)
		}
	}
	if _, ok := exporters["magic_link_tokens"]; ok {
		t.Error("magic_link_tokens is exported: a restored token is a live login link")
	}
}

func TestExportCoversConfiguredStoreTables(t *testing.T) {
	t.Cleanup(func() { registerCanonicalErasers(); registerCanonicalExporters() })
	for _, ut := range []string{"users", "members"} {
		t.Run(ut, func(t *testing.T) { exportConfiguredStores(t, ut) })
	}
}

type exportedAuthTable struct {
	table, col string
	rows       int
}

func exportConfiguredStores(t *testing.T, userTable string) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	users, sessions := NewEntityUserStore(db, userTable), NewEntitySessionStore(db, "sessions")
	twofa, err := NewEntityTwoFAStore(db, "user_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	passkeys, _, passkeyPlugin := newConfiguredPasskeys(t, db)
	initAuthManager(t, AuthConfig{
		JWTSecret: "export-wiring", SessionCookie: "session_id", SessionTTL: time.Hour,
		UserStore: users, SessionStore: sessions,
	}, NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: twofa}), passkeyPlugin)
	ensureSchemas(t, twofa)

	id := seedUser(t, users, "export-wiring@example.com", "password123").GetID()
	okErr(t, users.MarkEmailVerified(ctx, id))
	okErr(t, users.SetUserName(ctx, id, "Ada"))
	seedAccountRows(t, users, sessions, twofa, passkeys, id, "g-1", "g-2")

	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	okErr(t, app.ExportData(ctx, dir, framework.WithExportPageSize(1)))
	tables := map[string]exportedAuthTable{
		"auth_users": {userTable, "id", 1}, "auth_sessions": {"sessions", "user_id", 1},
		"auth_twofa": {"user_twofa", "user_id", 1}, "users_oauth_links": {userTable + "_oauth_links", "user_id", 2},
		"auth_passkeys": {"passkeys", "user_id", 1},
	}
	assertExportedRows(t, dir, tables, id)
	if row := ndjsonRows(t, dir, "auth_users")[0]; row["name"] != "Ada" || (row["email_verified"] != true && row["email_verified"] != float64(1)) {
		t.Errorf("user row lost name or verified flag: %v", row)
	}
	assertAuthExportParity(t)
	restoreAndVerifyExport(t, app, db, dir, tables, users, twofa, id)
}

func restoreAndVerifyExport(t *testing.T, app *framework.App, db *sql.DB, dir string, tables map[string]exportedAuthTable, users *EntityUserStore, twofa *EntityTwoFAStore, id string) {
	t.Helper()
	ctx := context.Background()
	for _, m := range tables {
		pgExec(t, db, `DELETE FROM "`+m.table+`"`)
	}
	okErr(t, app.ImportData(ctx, dir))
	if st, err := twofa.GetTwoFA(ctx, id); err != nil || st == nil || !st.Enabled {
		t.Errorf("2FA after restore = %+v, %v", st, err)
	}
	if lu, err := users.FindByOAuth(ctx, "google", "g-1"); err != nil || lu == nil || lu.GetID() != id {
		t.Errorf("OAuth link after restore = %v, %v", lu, err)
	}
	if ok, err := users.IsEmailVerified(ctx, id); err != nil || !ok {
		t.Errorf("email verified after restore = %v, %v", ok, err)
	}
}

func assertExportedRows(t *testing.T, dir string, tables map[string]exportedAuthTable, id string) {
	t.Helper()
	for name, m := range tables {
		rows := ndjsonRows(t, dir, name)
		if len(rows) != m.rows {
			t.Errorf("%s holds %d row(s), want %d: %v", name, len(rows), m.rows, rows)
		}
		for _, r := range rows {
			if r[m.col] != id {
				t.Errorf("%s row %v does not name %s", name, r, id)
			}
		}
	}
}
