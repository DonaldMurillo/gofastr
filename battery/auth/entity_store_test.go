package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"golang.org/x/crypto/bcrypt"
)

// ─── compact assertion helpers & shared test fixtures ───────────────────────

func okErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got err %v, want %v", err, target)
	}
}

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	pgExec(t, db, `CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL,
		roles TEXT DEFAULT '["user"]', password_set BOOLEAN NOT NULL DEFAULT FALSE
	)`)
	pgExec(t, db, `CREATE TABLE sessions (
		id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL,
		created_at DATETIME NOT NULL, expires_at DATETIME NOT NULL,
		two_factor_verified BOOLEAN NOT NULL DEFAULT FALSE, pending_two_factor BOOLEAN NOT NULL DEFAULT FALSE
	)`)
	return db
}

func insertExpiredSession(t *testing.T, store *EntitySessionStore, userID string) string {
	t.Helper()
	tok, err := newSessionToken()
	okErr(t, err)
	now := time.Now().UTC()
	pgExec(t, store.db, store.qTable("INSERT INTO %s (id, token, user_id, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)"),
		"exp-"+tok, sha256hex(tok), userID, now, now.Add(-time.Hour))
	return tok
}

func cookieNamed(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

type oauthLinkFixture struct {
	db    *sql.DB
	store *EntityUserStore
	ctx   context.Context
}

func newOAuthLinkFixture(t *testing.T) *oauthLinkFixture {
	t.Helper()
	db := setupTestDB(t)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store, ctx := NewEntityUserStore(db, "users"), context.Background()
	okErr(t, store.EnsureSchema(ctx))
	return &oauthLinkFixture{db: db, store: store, ctx: ctx}
}

func (f *oauthLinkFixture) createUser(t *testing.T, email string) User {
	t.Helper()
	u, err := f.store.CreateUser(f.ctx, email, "irrelevant-hash", []string{"user"})
	okErr(t, err)
	return u
}

func newTwoFAStore(t *testing.T) *EntityTwoFAStore {
	t.Helper()
	s, err := NewEntityTwoFAStore(sqltest.OpenMemory(t), "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	okErr(t, s.EnsureSchema(context.Background()))
	return s
}

func hashCode(t *testing.T, code string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.MinCost)
	okErr(t, err)
	return string(h)
}

func assertTwoFAReenrolKeepsNewCodes(t *testing.T, s *EntityTwoFAStore) {
	t.Helper()
	ctx := context.Background()
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "A1"), hashCode(t, "A2")}}))
	var hookFired bool
	s.casTestHook = func() {
		if hookFired {
			return
		}
		hookFired = true
		okErr(t, s.DeleteTwoFA(ctx, "u1"))
		okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "B1"), hashCode(t, "B2")}}))
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "A1"); err != nil || ok {
		t.Fatalf("stale A1 after re-enrol = %v, %v", ok, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "B1"); err != nil || !ok {
		t.Fatalf("fresh B1 = %v, %v", ok, err)
	}
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || len(got.BackupCodes) != 1 {
		t.Fatalf("remaining codes = %+v, %v; want 1", got, err)
	}
}

type flakyUserStore struct {
	err          error
	createCalled bool
}

func (s *flakyUserStore) FindByEmail(context.Context, string) (User, string, error) {
	return nil, "", s.err
}
func (s *flakyUserStore) FindByID(context.Context, string) (User, error) { return nil, s.err }
func (s *flakyUserStore) CreateUser(_ context.Context, email, _ string, _ []string) (User, error) {
	s.createCalled = true
	return &BasicUser{ID: "auto-created", Email: email, Roles: []string{"user"}}, nil
}
func (s *flakyUserStore) FindByOAuth(context.Context, string, string) (User, error) {
	return nil, s.err
}
func (s *flakyUserStore) LinkOAuth(context.Context, string, string, string) error { return s.err }
func (s *flakyUserStore) UpdateRoles(context.Context, string, []string) error     { return s.err }

type stubOAuthProvider struct {
	name        string
	userInfo    *OAuth2UserInfo
	exchangeErr error
}

func (p *stubOAuthProvider) Name() string                { return p.name }
func (p *stubOAuthProvider) AuthURL(state string) string { return "https://example.com?state=" + state }
func (p *stubOAuthProvider) ExchangeCode(context.Context, string) (*OAuth2Token, error) {
	if p.exchangeErr != nil {
		return nil, p.exchangeErr
	}
	return &OAuth2Token{AccessToken: "tok", Expiry: time.Now().Add(time.Hour)}, nil
}
func (p *stubOAuthProvider) FetchUserInfo(context.Context, string) (*OAuth2UserInfo, error) {
	return p.userInfo, nil
}

// ─── EntityUserStore & EntitySessionStore core tests ────────────────────────

func TestEntityUserStore_CreateAndFind(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	hash, err := HashPassword("secret123")
	okErr(t, err)
	user, err := store.CreateUser(ctx, "alice@test.com", hash, []string{"admin", "editor"})
	if err != nil || user.GetID() == "" || user.GetEmail() != "alice@test.com" {
		t.Fatalf("CreateUser = %v, %v", user, err)
	}
	found, foundHash, err := store.FindByEmail(ctx, "alice@test.com")
	if err != nil || found.GetID() != user.GetID() || !CheckPassword("secret123", foundHash) {
		t.Fatalf("FindByEmail = %v, %v", found, err)
	}
	if byID, err := store.FindByID(ctx, user.GetID()); err != nil || byID.GetEmail() != "alice@test.com" {
		t.Fatalf("FindByID = %v, %v", byID, err)
	}
}

func TestEntityUserStore_FindByEmailNotFound(t *testing.T) {
	_, _, err := NewEntityUserStore(setupTestDB(t), "users").FindByEmail(context.Background(), "nobody@test.com")
	wantIs(t, err, ErrUserNotFound)
}

func TestEntityUserStore_FindByIDNotFound(t *testing.T) {
	_, err := NewEntityUserStore(setupTestDB(t), "users").FindByID(context.Background(), "nonexistent")
	wantIs(t, err, ErrUserNotFound)
}

func TestEntityUserStore_DuplicateEmail(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	h1, _ := HashPassword("pass1")
	_, err := store.CreateUser(ctx, "dup@test.com", h1, []string{"user"})
	okErr(t, err)
	h2, _ := HashPassword("pass2")
	if _, err := store.CreateUser(ctx, "dup@test.com", h2, []string{"user"}); err == nil {
		t.Fatal("expected error on duplicate email")
	}
}

func TestEntityUserStore_RolesParsing(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	hash, _ := HashPassword("password1")
	_, err := store.CreateUser(ctx, "roles@test.com", hash, []string{"admin", "editor"})
	okErr(t, err)
	found, _, err := store.FindByEmail(ctx, "roles@test.com")
	if err != nil || !slices.Equal(found.GetRoles(), []string{"admin", "editor"}) {
		t.Fatalf("roles = %v, %v", found, err)
	}
}

func TestEntitySessionStore_CreateAndGet(t *testing.T) {
	store, ctx := NewEntitySessionStore(setupTestDB(t), "sessions"), context.Background()
	sess, err := store.Create(ctx, "user-1", time.Hour)
	if err != nil || sess.Token == "" || sess.UserID != "user-1" {
		t.Fatalf("Create = %+v, %v", sess, err)
	}
	if found, err := store.Get(ctx, sess.Token); err != nil || found.UserID != "user-1" {
		t.Fatalf("Get = %+v, %v", found, err)
	}
}

func TestEntitySessionStore_GetNotFound(t *testing.T) {
	_, err := NewEntitySessionStore(setupTestDB(t), "sessions").Get(context.Background(), "nonexistent")
	wantIs(t, err, ErrSessionNotFound)
}

func TestEntitySessionStore_Delete(t *testing.T) {
	store, ctx := NewEntitySessionStore(setupTestDB(t), "sessions"), context.Background()
	sess, _ := store.Create(ctx, "user-1", time.Hour)
	okErr(t, store.Delete(ctx, sess.Token))
	_, err := store.Get(ctx, sess.Token)
	wantIs(t, err, ErrSessionNotFound)
}

func TestEntitySessionStore_ExpiredSession(t *testing.T) {
	store := NewEntitySessionStore(setupTestDB(t), "sessions")
	_, err := store.Get(context.Background(), insertExpiredSession(t, store, "user-1"))
	wantIs(t, err, ErrSessionNotFound)
}

func TestEntitySessionStore_Cleanup(t *testing.T) {
	store, ctx := NewEntitySessionStore(setupTestDB(t), "sessions"), context.Background()
	store.lastSweep = time.Now()
	insertExpiredSession(t, store, "user-1")
	fresh, _ := store.Create(ctx, "user-2", time.Hour)
	if n, err := store.Cleanup(ctx); err != nil || n != 1 {
		t.Fatalf("Cleanup = %d, %v; want 1", n, err)
	}
	_, err := store.Get(ctx, fresh.Token)
	okErr(t, err)
}

func TestUserEntityFields(t *testing.T) {
	fields := UserEntityFields()
	if len(fields) != 5 {
		t.Fatalf("expected 5 fields, got %d", len(fields))
	}
	names := map[string]bool{}
	for _, f := range fields {
		names[f.Name] = true
	}
	for _, want := range []string{"email", "password_hash", "roles", "password_set", "email_verified"} {
		if !names[want] {
			t.Fatalf("missing expected field %q", want)
		}
	}
}

func TestSessionEntityFields(t *testing.T) {
	if fields := SessionEntityFields(); len(fields) != 6 {
		t.Fatalf("expected 6 fields, got %d", len(fields))
	}
}

func TestEntitySessionStore_ImplementsSessionTwoFAMarker(t *testing.T) {
	var iface any = (*EntitySessionStore)(nil)
	if _, ok := iface.(SessionTwoFAMarker); !ok {
		t.Fatal("*EntitySessionStore must implement SessionTwoFAMarker")
	}
}

func TestEntitySessionStore_MarkAndGetTwoFA(t *testing.T) {
	store, ctx := NewEntitySessionStore(setupTestDB(t), "sessions"), context.Background()
	sess, err := store.Create(ctx, "user-x", time.Hour)
	if err != nil || sess.TwoFactorVerified {
		t.Fatalf("Create = %+v, %v", sess, err)
	}
	okErr(t, store.MarkTwoFactorVerified(ctx, sess.Token))
	if loaded, err := store.Get(ctx, sess.Token); err != nil || !loaded.TwoFactorVerified {
		t.Fatalf("Get after mark = %+v, %v", loaded, err)
	}
}

func TestEntitySessionStore_RequireTwoFA_EndToEnd(t *testing.T) {
	db, twofa := setupTestDB(t), NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigProd(),
		rigSessionStore(NewEntitySessionStore(db, "sessions")),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa),
	)
	user := rig.seedUser("x@example.com", "password123")
	secret := GenerateSecret()
	okErr(t, twofa.store.SetTwoFA(context.Background(), user.GetID(), &TwoFAState{Enabled: true, Secret: secret, Verified: true}))
	_, ck := rig.mintSession(user.GetID())
	rig.router.Get("/protected", SessionMiddleware(rig.mgr)(twofa.RequireTwoFA()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))).(http.HandlerFunc))

	w := rig.postJSON("/auth/2fa/challenge", map[string]string{"code": GenerateTOTP(secret, uint64(time.Now().Unix())/30)}, withCookie(ck))
	wantCode(t, w, http.StatusOK)
	if rotated := findCookie(w, rig.mgr.Config().SessionCookie); rotated != nil {
		ck = rotated
	}
	wantCode(t, rig.get("/protected", withCookie(ck)), http.StatusOK)
}

func TestSessionTTL_DefaultIsNonZero(t *testing.T) {
	cfg := AuthConfig{}
	cfg.defaults()
	if cfg.SessionTTL <= 0 {
		t.Fatalf("SessionTTL after defaults() = %v, want > 0", cfg.SessionTTL)
	}
}

func TestEntitySessionStore_RejectsNonPositiveTTL(t *testing.T) {
	store := NewEntitySessionStore(setupTestDB(t), "sessions")
	for _, ttl := range []time.Duration{0, -time.Second} {
		if _, err := store.Create(context.Background(), "user-1", ttl); err == nil {
			t.Fatalf("Create(ttl=%v) must error", ttl)
		}
	}
}

func TestEntityUserStore_HasPasswordDistinguishesNoPasswordCreate(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	hash, _ := HashPassword("real-password")
	pwUser, err := store.CreateUser(ctx, "pw@test.com", hash, []string{"user"})
	okErr(t, err)
	oauthUser, err := store.CreateUserNoPassword(ctx, "oauth@test.com", []string{"user"})
	okErr(t, err)
	if has, err := store.HasPassword(ctx, pwUser.GetID()); err != nil || !has {
		t.Fatalf("HasPassword(pw) = %v, %v; want true", has, err)
	}
	if has, err := store.HasPassword(ctx, oauthUser.GetID()); err != nil || has {
		t.Fatalf("HasPassword(oauth) = %v, %v; want false", has, err)
	}
}

func TestEntityUserStore_SetPasswordFlipsHasPassword(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	u, err := store.CreateUserNoPassword(ctx, "oauth@test.com", []string{"user"})
	okErr(t, err)
	if has, _ := store.HasPassword(ctx, u.GetID()); has {
		t.Fatal("precondition: expected HasPassword=false")
	}
	newHash, _ := HashPassword("new-real-password")
	okErr(t, store.SetPassword(ctx, u.GetID(), newHash))
	if has, err := store.HasPassword(ctx, u.GetID()); err != nil || !has {
		t.Fatalf("HasPassword post-SetPassword = %v, %v; want true", has, err)
	}
	wantIs(t, store.SetPassword(ctx, "no-such-user", newHash), ErrUserNotFound)
}

func TestEntityUserStore_DuplicateEmail_ReturnsErrEmailTaken(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	hash, _ := HashPassword("pwlong123")
	_, err := store.CreateUser(ctx, "alice@test.com", hash, []string{"user"})
	okErr(t, err)
	_, err = store.CreateUser(ctx, "alice@test.com", hash, []string{"user"})
	wantIs(t, err, ErrEmailTaken)
}

func TestEntityStoreListUsersPaginates(t *testing.T) {
	store, ctx := NewEntityUserStore(setupTestDB(t), "users"), context.Background()
	hash, _ := HashPassword("password123")
	for _, e := range []string{"u2@x.com", "u0@x.com", "u4@x.com", "u1@x.com", "u3@x.com"} {
		_, err := store.CreateUser(ctx, e, hash, []string{"editor", "viewer"})
		okErr(t, err)
	}
	for _, tc := range []struct {
		opts ListUsersOptions
		want []string
	}{
		{ListUsersOptions{Limit: 2, Offset: 0}, []string{"u0@x.com", "u1@x.com"}},
		{ListUsersOptions{Limit: 2, Offset: 2}, []string{"u2@x.com", "u3@x.com"}},
		{ListUsersOptions{Limit: 2, Offset: 4}, []string{"u4@x.com"}},
		{ListUsersOptions{Limit: 10, Offset: 100}, nil},
	} {
		page, total, err := store.ListUsers(ctx, tc.opts)
		if err != nil || total != 5 || !slices.Equal(emailsOf(page), tc.want) {
			t.Fatalf("ListUsers(%+v) = (%v, %d, %v); want (%v, 5)", tc.opts, emailsOf(page), total, err, tc.want)
		}
		if len(page) > 0 && !slices.Equal(page[0].GetRoles(), []string{"editor", "viewer"}) {
			t.Fatalf("roles = %v, want [editor viewer]", page[0].GetRoles())
		}
	}
}

func emailsOf(users []User) []string {
	if len(users) == 0 {
		return nil
	}
	out := make([]string, len(users))
	for i, u := range users {
		out[i] = u.GetEmail()
	}
	return out
}

// ─── SQLite login/logout lifecycle ──────────────────────────────────────────

func TestEntityStoresSQLiteLoginLogoutLifecycle(t *testing.T) {
	db := sqltest.OpenMemory(t)
	rig := newAuthRig(t, rigProd(), rigUserStore(NewEntityUserStore(db, "users")), rigSessionStore(NewEntitySessionStore(db, "sessions")), rigCore())
	rig.seedUser("alice@example.com", "securepass123")
	ck := rig.loginCookie("alice@example.com", "securepass123")
	if n := countRows(t, db, "sessions"); n != 1 {
		t.Fatalf("sessions after login = %d, want 1", n)
	}
	wantCode(t, rig.get("/auth/me", withCookie(ck)), http.StatusOK)
	if w := rig.postJSON("/auth/logout", nil, withCookie(ck)); w.Code != http.StatusNoContent && w.Code != http.StatusOK {
		t.Fatalf("logout status = %d", w.Code)
	}
	if n := countRows(t, db, "sessions"); n != 0 {
		t.Fatalf("sessions after logout = %d, want 0", n)
	}
	wantCode(t, rig.get("/auth/me", withCookie(ck)), http.StatusUnauthorized)
}

// ─── transactional account operations ───────────────────────────────────────

func runInTx(t *testing.T, db *sql.DB, fn func(*sql.Tx) error, end func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	okErr(t, err)
	res := fn(tx)
	okErr(t, end(tx))
	return res
}

func TestCreateUserTxFollowsItsTransaction(t *testing.T) {
	db := setupTestDB(t)
	store, ctx := NewEntityUserStore(db, "users"), context.Background()
	create := func(end func(*sql.Tx) error) error {
		return runInTx(t, db, func(tx *sql.Tx) error {
			_, err := store.CreateUserNoPasswordTx(ctx, tx, "new@test.com", []string{"client"})
			return err
		}, end)
	}
	okErr(t, create((*sql.Tx).Rollback))
	_, _, err := store.FindByEmail(ctx, "new@test.com")
	wantIs(t, err, ErrUserNotFound)
	okErr(t, create((*sql.Tx).Commit))
	u, _, err := store.FindByEmail(ctx, "new@test.com")
	okErr(t, err)
	if has, err := store.HasPassword(ctx, u.GetID()); err != nil || has {
		t.Fatalf("HasPassword = %v, %v; want false", has, err)
	}
	wantIs(t, create((*sql.Tx).Rollback), ErrEmailTaken)
}

func deleteUserRig(t *testing.T) (*sql.DB, *EntityUserStore, User, *http.Cookie, http.Handler) {
	t.Helper()
	db, ctx := sqltest.OpenMemory(t), context.Background()
	store, sessions := NewEntityUserStore(db, "accounts"), NewEntitySessionStore(db, "account_sessions")
	mgr := New(AuthConfig{JWTSecret: "delete-user-test-secret", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: store, SessionStore: sessions})
	ensureSchemas(t, store, sessions)
	u, err := store.CreateUserNoPassword(ctx, "leaving@test.com", []string{"client"})
	okErr(t, err)
	okErr(t, store.LinkOAuth(ctx, u.GetID(), "github", "gh-1"))
	sess, err := sessions.Create(ctx, u.GetID(), time.Hour)
	okErr(t, err)
	who := SessionMiddleware(mgr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := SessionFrom(r.Context()); ok {
			_, _ = w.Write([]byte(u.GetID()))
		}
	}))
	return db, store, u, &http.Cookie{Name: "session_id", Value: sess.Token}, who
}

func signedInAs(h http.Handler, c *http.Cookie) string {
	return serveReq(h, http.MethodGet, "/", nil, withCookie(c)).Body.String()
}

func TestDeleteUserTxEndsAccess(t *testing.T) {
	db, store, u, ck, who := deleteUserRig(t)
	ctx := context.Background()
	pgExec(t, db, `CREATE TABLE audit_log (actor_id TEXT); INSERT INTO audit_log VALUES ('`+u.GetID()+`')`)
	if got := signedInAs(who, ck); got != u.GetID() {
		t.Fatalf("before: %q, want %q", got, u.GetID())
	}
	okErr(t, runInTx(t, db, func(tx *sql.Tx) error { return store.DeleteUserTx(ctx, tx, u.GetID()) }, (*sql.Tx).Commit))
	if got := signedInAs(who, ck); got != "" {
		t.Fatalf("after: old session signed in as %q", got)
	}
	_, err := store.FindByOAuth(ctx, "github", "gh-1")
	wantIs(t, err, ErrUserNotFound)
	if n := countRows(t, db, "accounts_oauth_links"); n != 0 {
		t.Fatalf("provider links left = %d, want 0", n)
	}
	if n := countRows(t, db, "audit_log WHERE actor_id = $1", u.GetID()); n != 1 {
		t.Fatalf("audit rows kept = %d, want 1", n)
	}
	again, err := store.CreateUserNoPassword(ctx, "leaving@test.com", []string{"client"})
	okErr(t, err)
	okErr(t, store.LinkOAuth(ctx, again.GetID(), "github", "gh-1"))
	if got := signedInAs(who, ck); got != "" {
		t.Fatalf("old session came back as %q", got)
	}
	wantIs(t, runInTx(t, db, func(tx *sql.Tx) error { return store.DeleteUserTx(ctx, tx, "nobody") }, (*sql.Tx).Rollback), ErrUserNotFound)
}

func TestDeleteUserTxFollowsItsTransaction(t *testing.T) {
	db, store, u, ck, who := deleteUserRig(t)
	ctx := context.Background()
	okErr(t, runInTx(t, db, func(tx *sql.Tx) error { return store.DeleteUserTx(ctx, tx, u.GetID()) }, (*sql.Tx).Rollback))
	if got := signedInAs(who, ck); got != u.GetID() {
		t.Fatalf("after rollback: %q, want %q", got, u.GetID())
	}
	_, err := store.FindByOAuth(ctx, "github", "gh-1")
	okErr(t, err)
}

func TestChangeEmailTxMovesTheAccount(t *testing.T) {
	db, store, u, ck, who := deleteUserRig(t)
	ctx := context.Background()
	change := func(email string, end func(*sql.Tx) error) error {
		return runInTx(t, db, func(tx *sql.Tx) error { return store.ChangeEmailTx(ctx, tx, u.GetID(), email) }, end)
	}
	okErr(t, change("undone@test.com", (*sql.Tx).Rollback))
	_, _, err := store.FindByEmail(ctx, "leaving@test.com")
	okErr(t, err)
	okErr(t, change("moved@test.com", (*sql.Tx).Commit))
	_, _, err = store.FindByEmail(ctx, "leaving@test.com")
	wantIs(t, err, ErrUserNotFound)
	if moved, _, err := store.FindByEmail(ctx, "moved@test.com"); err != nil || moved.GetID() != u.GetID() {
		t.Fatalf("new address = %v, %v", moved, err)
	}
	if ok, err := store.IsEmailVerified(ctx, u.GetID()); err != nil || !ok {
		t.Fatalf("verified = %v, %v", ok, err)
	}
	if got := signedInAs(who, ck); got != u.GetID() {
		t.Fatalf("open session signed in as %q", got)
	}
}

func TestChangeEmailTxRefuses(t *testing.T) {
	db, store, u, _, _ := deleteUserRig(t)
	ctx := context.Background()
	_, err := store.CreateUserNoPassword(ctx, "taken@test.com", nil)
	okErr(t, err)
	change := func(id, email string, end func(*sql.Tx) error) error {
		return runInTx(t, db, func(tx *sql.Tx) error { return store.ChangeEmailTx(ctx, tx, id, email) }, end)
	}
	wantIs(t, change(u.GetID(), "taken@test.com", (*sql.Tx).Rollback), ErrEmailTaken)
	wantIs(t, change("nobody", "new@test.com", (*sql.Tx).Rollback), ErrUserNotFound)
	pgExec(t, db, `ALTER TABLE accounts ADD COLUMN deleted_at DATETIME`)
	okErr(t, change(u.GetID(), "live@test.com", (*sql.Tx).Rollback))
	pgExec(t, db, `UPDATE accounts SET deleted_at = '2026-01-02' WHERE id = $1`, u.GetID())
	wantIs(t, change(u.GetID(), "new@test.com", (*sql.Tx).Commit), ErrUserNotFound)
}

func TestTxAccountWritesRefuseUnstorableIDs(t *testing.T) {
	db, store, _, _, _ := deleteUserRig(t)
	ctx := context.Background()
	for i, id := range []string{"a\x00b", "a\xffb"} {
		email := fmt.Sprintf("odd%d@test.com", i)
		pgExec(t, db, `INSERT INTO accounts (id, email, password_hash, roles) VALUES ($1, $2, '', '[]')`, id, email)
		wantIs(t, runInTx(t, db, func(tx *sql.Tx) error { return store.ChangeEmailTx(ctx, tx, id, "moved@test.com") }, (*sql.Tx).Commit), ErrUserNotFound)
		wantIs(t, runInTx(t, db, func(tx *sql.Tx) error { return store.DeleteUserTx(ctx, tx, id) }, (*sql.Tx).Commit), ErrUserNotFound)
		if n := countRows(t, db, "accounts WHERE email = $1", email); n != 1 {
			t.Errorf("row of %q modified: count=%d", id, n)
		}
	}
}

// ─── concurrency, fail-closed, soft-delete & session sweep ──────────────────

func newEntitySecurityStore(t *testing.T) (*sql.DB, *EntityUserStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	store := NewEntityUserStore(db, "users")
	ensureSchemas(t, store)
	return db, store
}

func TestConcurrentCreateSameEmailOneWinner(t *testing.T) {
	db, store := newEntitySecurityStore(t)
	const N = 16
	var mu sync.Mutex
	var won, takenErr int
	var otherErr []error
	runConcurrent(N, func(int) {
		_, err := store.CreateUser(context.Background(), "race@example.com", "hash", []string{"user"})
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrEmailTaken):
			takenErr++
		default:
			otherErr = append(otherErr, err)
		}
	})
	for _, err := range otherErr {
		t.Errorf("concurrent duplicate surfaced raw error: %v", err)
	}
	if won != 1 || takenErr != N-1 || countRows(t, db, "users WHERE email = 'race@example.com'") != 1 {
		t.Errorf("uniqueness under contention: won=%d taken=%d", won, takenErr)
	}
}

func TestConcurrentCreateDistinctEmailsAllPersist(t *testing.T) {
	db, store := newEntitySecurityStore(t)
	const N = 24
	errs := make([]error, N)
	runConcurrent(N, func(i int) {
		_, errs[i] = store.CreateUser(context.Background(), "user"+string(rune('a'+i))+"@example.com", "hash", []string{"user"})
	})
	for i, err := range errs {
		if err != nil {
			t.Errorf("create %d failed: %v", i, err)
		}
	}
	if n := countRows(t, db, "users"); n != N {
		t.Errorf("concurrent creates lost rows: %d, want %d", n, N)
	}
}

func TestPasswordSettersUnknownUserFailClosed(t *testing.T) {
	_, store := newEntitySecurityStore(t)
	ctx := context.Background()
	wantIs(t, store.SetPassword(ctx, "ghost", "newhash"), ErrUserNotFound)
	if has, err := store.HasPassword(ctx, "ghost"); !errors.Is(err, ErrUserNotFound) || has {
		t.Errorf("HasPassword(unknown) = (%v, %v), want (false, ErrUserNotFound)", has, err)
	}
}

func TestSoftDeletedUserCannotSignIn(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`)
	users := NewEntityUserStore(db, "users")
	rig := newAuthRig(t, rigProd(), rigUserStore(users), rigSessionStore(NewEntitySessionStore(db, "sessions")), rigCore())
	u := rig.seedUser("gone@example.com", "securepass123")
	creds := map[string]string{"email": "gone@example.com", "password": "securepass123"}
	ck := rig.loginCookie("gone@example.com", "securepass123")
	wantCode(t, rig.get("/auth/me", withCookie(ck)), http.StatusOK)

	pgExec(t, db, `UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), u.GetID())
	_, err := users.FindByID(ctx, u.GetID())
	wantIs(t, err, ErrUserNotFound)
	_, _, err = users.FindByEmail(ctx, "gone@example.com")
	wantIs(t, err, ErrUserNotFound)
	if list, total, err := users.ListUsers(ctx, ListUsersOptions{Limit: 10}); err != nil || len(list) != 0 || total != 0 {
		t.Errorf("ListUsers = (%d, %d, %v), want empty", len(list), total, err)
	}
	if rig.postJSON("/auth/login", creds).Code == http.StatusOK {
		t.Error("SECURITY: trashed user signed in with password")
	}
	if rig.get("/auth/me", withCookie(ck)).Code == http.StatusOK {
		t.Error("SECURITY: trashed user's session still resolves")
	}
	pgExec(t, db, `UPDATE users SET deleted_at = NULL WHERE id = ?`, u.GetID())
	_, err = users.FindByID(ctx, u.GetID())
	okErr(t, err)
	wantCode(t, rig.postJSON("/auth/login", creds), http.StatusOK)
}

func TestSoftDeleteSeenAfterLateMigrate(t *testing.T) {
	ctx, db := context.Background(), sqltest.OpenMemory(t)
	usersEntity := UserEntityConfig()
	usersEntity.Scope = &entity.ScopeConfig{SoftDelete: true}
	app := framework.NewApp(framework.WithDB(db))
	app.Entity("users", usersEntity)
	users := NewEntityUserStore(db, "users")
	users.reprobeEvery = 0
	rig := newAuthRig(t, rigProd(), rigUserStore(users), rigSessionStore(NewEntitySessionStore(db, "sessions")), rigCore())
	okErr(t, framework.AutoMigratePlanContext(ctx, db, app.MigrationPlan()))
	rig.seedUser("gone@example.com", "securepass123")
	ck := rig.loginCookie("gone@example.com", "securepass123")
	pgExec(t, db, `UPDATE users SET deleted_at = ? WHERE email = ?`, time.Now().UTC(), "gone@example.com")
	if rig.postJSON("/auth/login", map[string]string{"email": "gone@example.com", "password": "securepass123"}).Code == http.StatusOK {
		t.Error("SECURITY: soft-deleted user signed in after late migrate")
	}
	if rig.get("/auth/me", withCookie(ck)).Code == http.StatusOK {
		t.Error("SECURITY: soft-deleted user's session resolved after late migrate")
	}
}

func TestSoftDeleteFilterNeverTurnsOff(t *testing.T) {
	ctx, db := context.Background(), sqltest.OpenMemory(t)
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`)
	users := NewEntityUserStore(db, "users")
	seedUser(t, users, "gone@example.com", "securepass123")
	pgExec(t, db, `UPDATE users SET deleted_at = ? WHERE email = ?`, time.Now().UTC(), "gone@example.com")
	_, _, err := users.FindByEmail(ctx, "gone@example.com")
	wantIs(t, err, ErrUserNotFound)
	users.noteDeleted(false)
	_, _, err = users.FindByEmail(ctx, "gone@example.com")
	wantIs(t, err, ErrUserNotFound)
}

func TestSoftDeletedUserHiddenPostgres(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `ALTER TABLE users ADD COLUMN deleted_at TIMESTAMPTZ`)
	users := NewEntityUserStore(db, "users")
	ensureSchemas(t, users)
	u, err := users.CreateUser(ctx, "gone@example.com", "x", []string{"user"})
	okErr(t, err)
	pgExec(t, db, `UPDATE users SET deleted_at = now() WHERE id = $1`, u.GetID())
	_, err = users.FindByID(ctx, u.GetID())
	wantIs(t, err, ErrUserNotFound)
	_, _, err = users.FindByEmail(ctx, "gone@example.com")
	wantIs(t, err, ErrUserNotFound)
}

func TestEntitySessionSweepRunsOutsideItsMutex(t *testing.T) {
	db, ctx := setupTestDB(t), context.Background()
	db.SetMaxOpenConns(1)
	store := NewEntitySessionStore(db, "sessions")
	conn, err := db.Conn(ctx)
	okErr(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		store.sweepExpiredOnCreate(ctx, time.Now())
	}()
	deadline := time.Now().Add(2 * time.Second)
	for db.Stats().WaitCount == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if db.Stats().WaitCount == 0 {
		t.Fatal("sweep never reached its DELETE")
	}
	free := store.sweepMu.TryLock()
	if free {
		store.sweepMu.Unlock()
	}
	_ = conn.Close()
	<-done
	if !free {
		t.Fatal("sweepMu is held while DELETE waits")
	}
}

func TestEntitySessionSweepFailureRetriesLater(t *testing.T) {
	db, ctx := setupTestDB(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	insertExpiredSession(t, store, "user-1")
	pgExec(t, db, `CREATE TRIGGER no_delete BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'sweep refused'); END`)
	_, err := store.Create(ctx, "user-2", time.Hour)
	okErr(t, err)
	pgExec(t, db, `DROP TRIGGER no_delete`)
	staleRows := func() int { return countRows(t, db, "sessions WHERE expires_at < $1", time.Now().UTC()) }
	_, err = store.Create(ctx, "user-3", time.Hour)
	okErr(t, err)
	if staleRows() != 1 {
		t.Fatal("Create right after failed sweep swept again")
	}
	store.sweepMu.Lock()
	store.lastSweep = store.lastSweep.Add(-sessionSweepRetry)
	store.sweepMu.Unlock()
	_, err = store.Create(ctx, "user-4", time.Hour)
	okErr(t, err)
	if staleRows() != 0 {
		t.Fatal("failed sweep did not retry after sessionSweepRetry")
	}
}

// ─── OAuth links on EntityUserStore ─────────────────────────────────────────

func TestEntityOAuthLinks_TableProvisioned(t *testing.T) {
	f := newOAuthLinkFixture(t)
	var name, kind string
	if err := f.db.QueryRow("SELECT name, type FROM sqlite_master WHERE name = 'users_oauth_links'").Scan(&name, &kind); err != nil || name != "users_oauth_links" || !strings.EqualFold(kind, "table") {
		t.Fatalf("link table missing/wrong: %q %q %v", name, kind, err)
	}
	cols, err := f.db.Query("PRAGMA table_info(users_oauth_links)")
	okErr(t, err)
	defer cols.Close()
	count, provPK, provIDPK := 0, 0, 0
	for cols.Next() {
		var cid, notnull, pkOrd int
		var cn, ct string
		var dflt sql.NullString
		okErr(t, cols.Scan(&cid, &cn, &ct, &notnull, &dflt, &pkOrd))
		count++
		if cn == "provider" {
			provPK = pkOrd
		} else if cn == "provider_id" {
			provIDPK = pkOrd
		}
	}
	if err := cols.Err(); err != nil || count != 7 || provPK == 0 || provIDPK == 0 {
		t.Fatalf("columns=%d provPK=%d provIDPK=%d err=%v", count, provPK, provIDPK, err)
	}
}

func TestEntityOAuthLinks_FindByOAuthNotFound(t *testing.T) {
	f := newOAuthLinkFixture(t)
	if u, err := f.store.FindByOAuth(f.ctx, "google", "never-linked"); !errors.Is(err, ErrUserNotFound) || u != nil {
		t.Fatalf("FindByOAuth = %v, %v; want nil, ErrUserNotFound", u, err)
	}
}

func TestEntityOAuthLinks_FindByOAuthEmptyKey(t *testing.T) {
	f := newOAuthLinkFixture(t)
	_, err := f.store.FindByOAuth(f.ctx, "", "x")
	wantIs(t, err, ErrUserNotFound)
	_, err = f.store.FindByOAuth(f.ctx, "google", "")
	wantIs(t, err, ErrUserNotFound)
}

func TestEntityOAuthLinks_LinkAndFindRoundTrip(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), "google", "g-123"))
	if got, err := f.store.FindByOAuth(f.ctx, "google", "g-123"); err != nil || got.GetID() != u.GetID() {
		t.Fatalf("FindByOAuth = %v, %v; want %s", got, err, u.GetID())
	}
}

func TestEntityOAuthLinks_LinkIsIdempotent(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), "google", "g-1"))
	okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), "google", "g-1"))
	if n, err := f.store.countLinksForProvider(f.ctx, "google", "g-1"); err != nil || n != 1 {
		t.Fatalf("count = %d, %v; want 1", n, err)
	}
}

func TestEntityOAuthLinks_LinkDoesNotReassignOwner(t *testing.T) {
	f := newOAuthLinkFixture(t)
	first, second := f.createUser(t, "alice@example.com"), f.createUser(t, "alice2@example.com")
	okErr(t, f.store.LinkOAuth(f.ctx, first.GetID(), "google", "g-1"))
	okErr(t, f.store.LinkOAuth(f.ctx, second.GetID(), "google", "g-1"))
	if got, err := f.store.FindByOAuth(f.ctx, "google", "g-1"); err != nil || got.GetID() != first.GetID() {
		t.Fatalf("LinkOAuth flipped owner: got %v, %v", got, err)
	}
}

func TestEntityOAuthLinks_ConcurrentSamePairProducesOneRow(t *testing.T) {
	f := newOAuthLinkFixture(t)
	const N = 16
	users := make([]User, N)
	for i := range N {
		users[i] = f.createUser(t, fmt.Sprintf("user%02d@example.com", i))
	}
	runConcurrent(N, func(i int) { _ = f.store.LinkOAuth(f.ctx, users[i].GetID(), "github", "gh-777") })
	if n, err := f.store.countLinksForProvider(f.ctx, "github", "gh-777"); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v; want 1", n, err)
	}
	if got, err := f.store.FindByOAuth(f.ctx, "github", "gh-777"); err != nil || got == nil || got.GetID() == "" {
		t.Fatalf("FindByOAuth after race = %v, %v", got, err)
	}
}

func TestEntityOAuthLinks_EnrichedStoresProfile(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	prof := OAuthAccountProfile{Email: "alice@example.com", Name: "Alice", AvatarURL: "https://example.com/a.png"}
	okErr(t, f.store.LinkOAuthEnriched(f.ctx, u.GetID(), "google", "g-1", prof))
	accts, err := f.store.ListAccounts(f.ctx, u.GetID())
	if err != nil || len(accts) != 1 {
		t.Fatalf("ListAccounts = %+v, %v", accts, err)
	}
	a := accts[0]
	if a.Provider != "google" || a.ProviderID != "g-1" || a.Email != prof.Email || a.Name != prof.Name || a.AvatarURL != prof.AvatarURL || a.LinkedAt == nil || time.Since(*a.LinkedAt) > 5*time.Second {
		t.Fatalf("account mismatch: %+v", a)
	}
}

func TestEntityOAuthLinks_EnrichedRefreshesProfile(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	okErr(t, f.store.LinkOAuthEnriched(f.ctx, u.GetID(), "github", "gh-1", OAuthAccountProfile{Email: "alice@example.com", Name: "Alice", AvatarURL: "https://example.com/old.png"}))
	upd := OAuthAccountProfile{Email: "alice@new.example", Name: "Alice Smith", AvatarURL: "https://example.com/new.png"}
	okErr(t, f.store.LinkOAuthEnriched(f.ctx, u.GetID(), "github", "gh-1", upd))
	accts, err := f.store.ListAccounts(f.ctx, u.GetID())
	if err != nil || len(accts) != 1 || accts[0].Email != upd.Email || accts[0].Name != upd.Name || accts[0].AvatarURL != upd.AvatarURL {
		t.Fatalf("refreshed accounts = %+v, %v", accts, err)
	}
}

func TestEntityOAuthLinks_MultipleProvidersForOneUser(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	for _, p := range [][2]string{{"google", "g-1"}, {"github", "gh-1"}, {"keycloak", "kc-1"}} {
		okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), p[0], p[1]))
	}
	accts, err := f.store.ListAccounts(f.ctx, u.GetID())
	if err != nil || len(accts) != 3 || !slices.Equal([]string{accts[0].Provider, accts[1].Provider, accts[2].Provider}, []string{"github", "google", "keycloak"}) {
		t.Fatalf("accounts = %+v, %v", accts, err)
	}
}

func TestEntityOAuthLinks_UnlinkRemovesProvider(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), "google", "g-1"))
	okErr(t, f.store.LinkOAuth(f.ctx, u.GetID(), "github", "gh-1"))
	okErr(t, f.store.UnlinkOAuth(f.ctx, u.GetID(), "google"))
	if accts, err := f.store.ListAccounts(f.ctx, u.GetID()); err != nil || len(accts) != 1 || accts[0].Provider != "github" {
		t.Fatalf("after unlink = %+v, %v", accts, err)
	}
}

func TestEntityOAuthLinks_UnlinkAbsentIsNotAnError(t *testing.T) {
	f := newOAuthLinkFixture(t)
	okErr(t, f.store.UnlinkOAuth(f.ctx, f.createUser(t, "alice@example.com").GetID(), "google"))
}

func TestEntityOAuthLinks_LinkOAuthRejectsEmpty(t *testing.T) {
	f := newOAuthLinkFixture(t)
	u := f.createUser(t, "alice@example.com")
	for _, tc := range []struct{ name, uid, prov, pid string }{
		{"empty user", "", "google", "g-1"},
		{"empty provider", u.GetID(), "", "g-1"},
		{"empty providerID", u.GetID(), "google", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := f.store.LinkOAuth(f.ctx, tc.uid, tc.prov, tc.pid); err == nil {
				t.Fatalf("LinkOAuth with %s must error", tc.name)
			}
		})
	}
}

func TestEntityOAuthLinks_CustomTableNameDerives(t *testing.T) {
	db := setupTestDB(t)
	pgExec(t, db, `CREATE TABLE custom_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, roles TEXT DEFAULT '[]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`)
	store := NewEntityUserStore(db, "custom_users")
	ensureSchemas(t, store)
	if got := store.oauthLinksTable(); got != "custom_users_oauth_links" {
		t.Fatalf("derived link table = %q", got)
	}
	if n := countRows(t, db, "sqlite_master WHERE name = 'custom_users_oauth_links'"); n != 1 {
		t.Fatal("derived link table not created")
	}
}

func TestUnlinkNullPasswordParity(t *testing.T) {
	check := func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT NOT NULL, password_hash TEXT NOT NULL, password_set BOOLEAN)`)
		store := NewEntityUserStore(db, "users")
		ensureSchemas(t, store)
		pgExec(t, db, "INSERT INTO users (id, email, password_hash) VALUES ('user', 'alice@example.test', '')")
		okErr(t, store.LinkOAuth(ctx, "user", "google", "remote-user"))
		if out, err := store.UnlinkOAuthGuarded(ctx, "user", "google"); out != UnlinkRefusedLast || err != nil {
			t.Errorf("unlink with NULL password flag = %v, %v", out, err)
		}
		if accts, err := store.ListAccounts(ctx, "user"); err != nil || len(accts) != 1 || accts[0].Provider != "google" {
			t.Fatalf("accounts after refusal = %+v, %v", accts, err)
		}
		pgExec(t, db, "UPDATE users SET password_set = TRUE WHERE id = 'user'")
		if out, err := store.UnlinkOAuthGuarded(ctx, "user", "google"); out != UnlinkRemoved || err != nil {
			t.Errorf("unlink with password flag = %v, %v", out, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { check(t, pgtest.DB(t)) })
}

// ─── EntityTwoFAStore on SQLite ─────────────────────────────────────────────

func TestEntityTwoFA_RoundTrip(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got != nil {
		t.Fatalf("unenrolled = %v, %v", got, err)
	}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, Secret: "JBSWY3DP", BackupCodes: []string{hashCode(t, "code-1")}, Verified: true}))
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || !got.Enabled || !got.Verified || got.Secret != "JBSWY3DP" || len(got.BackupCodes) != 1 {
		t.Fatalf("round-trip = %+v, %v", got, err)
	}
}

func TestEntityTwoFA_Upsert(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Secret: "first"}))
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Secret: "second", Enabled: true}))
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got.Secret != "second" || !got.Enabled {
		t.Fatalf("upsert = %+v, %v", got, err)
	}
}

func TestEntityTwoFA_Delete(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true}))
	okErr(t, s.DeleteTwoFA(ctx, "u1"))
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got != nil {
		t.Fatalf("after delete = %v, %v", got, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "nobody"))
}

func TestEntityTwoFA_ConsumeBackupCode(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "alpha"), hashCode(t, "beta")}}))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "wrong"); err != nil || ok {
		t.Fatalf("wrong code = %v, %v", ok, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("consume alpha = %v, %v", ok, err)
	}
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || len(got.BackupCodes) != 1 {
		t.Fatalf("after consume = %+v, %v", got, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || ok {
		t.Fatalf("double consume = %v, %v", ok, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "nobody", "alpha"); err != nil || ok {
		t.Fatalf("unenrolled consume = %v, %v", ok, err)
	}
}

func TestEntityTwoFA_CorruptCodesRowErrors(t *testing.T) {
	s := newTwoFAStore(t)
	pgExec(t, s.db, "INSERT INTO auth_twofa (user_id, enabled, secret, backup_codes, verified) VALUES ('u1', 1, '', 'not-json', 0)")
	if _, err := s.GetTwoFA(context.Background(), "u1"); err == nil {
		t.Fatal("corrupt backup_codes must error")
	}
}

func TestEntityTwoFA_NonCanonicalJSONStillConsumes(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	pgExec(t, s.db, "INSERT INTO auth_twofa (user_id, enabled, secret, backup_codes, verified) VALUES ('u1', 1, '', $1, 0)",
		fmt.Sprintf("[%q, %q]", hashCode(t, "alpha"), hashCode(t, "beta")))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("non-canonical consume = %v, %v", ok, err)
	}
	if ok, _ := s.ConsumeBackupCode(ctx, "u1", "alpha"); ok {
		t.Fatal("consumed code must not be reusable")
	}
}

func TestEntityTwoFA_ReenrolKeepsNewCodes(t *testing.T) {
	assertTwoFAReenrolKeepsNewCodes(t, newTwoFAStore(t))
}

func TestEntityTwoFA_EnsureSchemaAddsVersionToOldTable(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	pgExec(t, db, "CREATE TABLE auth_twofa (user_id TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified INTEGER NOT NULL DEFAULT 0)")
	s, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	ensureSchemas(t, s)
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "alpha")}}))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("ConsumeBackupCode after self-heal = %v, %v", ok, err)
	}
}

func TestTwoFAEntityFields_IncludesVersion(t *testing.T) {
	for _, f := range TwoFAEntityFields() {
		if f.Name == "version" {
			return
		}
	}
	t.Fatal("TwoFAEntityFields must include version")
}

func TestEntityTwoFA_RejectsBadTableName(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("NewEntityTwoFAStore must panic on unsafe table name")
		}
	}()
	NewEntityTwoFAStore(nil, "auth_twofa; DROP TABLE users --", testTwoFAStoreConfig())
}

func TestEntityTwoFA_PluginEnsuresSchema(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: store})))
	countRows(t, db, "auth_twofa")
}

func TestSetTwoFANilDeletesEnrollment(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	okErr(t, s.SetTwoFA(ctx, "u-nil", &TwoFAState{Enabled: true, Secret: "S", Verified: true}))
	okErr(t, s.SetTwoFA(ctx, "u-nil", nil))
	if got, err := s.GetTwoFA(ctx, "u-nil"); err != nil || got != nil {
		t.Errorf("SetTwoFA(nil) left enrollment %+v, %v", got, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "never-enrolled"))
}

// ─── DB error fail-closed tests ─────────────────────────────────────────────

func TestMagicLinkVerify_DBErrorDoesNotAutoCreate(t *testing.T) {
	store := &flakyUserStore{err: errors.New("connection refused")}
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: 15 * time.Minute})
	rig := newAuthRig(t, rigProd(), rigUserStore(store), rigPlugins(plugin))
	token, err := createPurposeToken(context.Background(), plugin.tokenStore, purposeMagicLink, "victim@example.com", 15*time.Minute)
	okErr(t, err)
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, magicConfirmReq(token))
	if store.createCalled || w.Code < 500 {
		t.Fatalf("createCalled=%v status=%d", store.createCalled, w.Code)
	}
	_, err = plugin.tokenStore.(MagicLinkTokenPeeker).PeekToken(context.Background(), token)
	okErr(t, err)
}

func TestOAuth2Callback_DBErrorDoesNotAutoCreate(t *testing.T) {
	store := &flakyUserStore{err: errors.New("connection refused")}
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"stub": &stubOAuthProvider{
			name: "stub", userInfo: &OAuth2UserInfo{ID: "ext-1", Email: "victim@example.com", Provider: "stub"},
		}},
		StateSecret: "test-secret-state-01",
	})
	rig := newAuthRig(t, rigProd(), rigUserStore(store), rigPlugins(plugin))
	state, err := plugin.generateState("stub", "")
	okErr(t, err)
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, oauthCallbackReq("/auth/oauth/stub/callback?state="+state+"&code=fakecode", state))
	if store.createCalled || w.Code < 500 {
		t.Fatalf("createCalled=%v status=%d", store.createCalled, w.Code)
	}
}

// ─── dialect probe caching ──────────────────────────────────────────────────

type probeConnector struct {
	base   driver.Driver
	probes atomic.Int32
	mode   atomic.Value
}

func newProbeDB(t *testing.T) (*sql.DB, *probeConnector) {
	t.Helper()
	open := sqltest.OpenMemory(t)
	c := &probeConnector{base: open.Driver()}
	_ = open.Close()
	c.mode.Store("")
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db, c
}

func (c *probeConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(":memory:")
	if err != nil {
		return nil, err
	}
	return probeConn{conn, c}, nil
}
func (c *probeConnector) Driver() driver.Driver { return c.base }

type probeConn struct {
	driver.Conn
	c *probeConnector
}

func (p probeConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "version()") {
		p.c.probes.Add(1)
		switch p.c.mode.Load() {
		case "postgres":
			return &versionRow{v: "PostgreSQL 16.0"}, nil
		case "fail":
			return nil, errors.New("read: connection reset by peer")
		}
	}
	if qc, ok := p.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, q, args)
	}
	return nil, driver.ErrSkip
}

func (p probeConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if ec, ok := p.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, q, args)
	}
	return nil, driver.ErrSkip
}

type versionRow struct {
	v    string
	done bool
}

func (r *versionRow) Columns() []string { return []string{"version"} }
func (r *versionRow) Close() error      { return nil }
func (r *versionRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.v
	return nil
}

func TestStoreProbesDialectOnce(t *testing.T) {
	db, c := newProbeDB(t)
	ctx := context.Background()
	us := NewEntityUserStore(db, "users")
	ensureSchemas(t, us)
	u, err := us.CreateUser(ctx, "a@x.test", "hash", []string{"user"})
	okErr(t, err)
	for range 10 {
		_, err := us.UnlinkOAuthGuarded(ctx, u.GetID(), "github")
		okErr(t, err)
	}
	if n := c.probes.Load(); n != 1 {
		t.Fatalf("user store probed %d times, want 1", n)
	}
	ss := NewEntitySessionStore(db, "sessions")
	ensureSchemas(t, ss, ss)
	if n := c.probes.Load(); n != 2 {
		t.Fatalf("session store probed %d times, want 1", n-1)
	}
}

func TestFailedProbeKeepsDialect(t *testing.T) {
	db, c := newProbeDB(t)
	us := NewEntityUserStore(db, "users")
	c.mode.Store("postgres")
	if d := us.sqlDialect(); d != migrate.DialectPostgres {
		t.Fatalf("first = %s, want postgres", d)
	}
	c.mode.Store("fail")
	if d := us.sqlDialect(); d != migrate.DialectPostgres || c.probes.Load() != 1 {
		t.Fatalf("after fail = %s (probes=%d), want postgres (1)", d, c.probes.Load())
	}
}

func TestFailedFirstProbeIsNotKept(t *testing.T) {
	db, c := newProbeDB(t)
	us := NewEntityUserStore(db, "users")
	c.mode.Store("fail")
	if d := us.sqlDialect(); d != migrate.DialectSQLite {
		t.Fatalf("unreachable = %s, want sqlite", d)
	}
	c.mode.Store("postgres")
	if d := us.sqlDialect(); d != migrate.DialectPostgres {
		t.Fatalf("recovered = %s, want postgres", d)
	}
}

func TestStoresUseCachedDialect(t *testing.T) {
	files, err := filepath.Glob("*.go")
	okErr(t, err)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "dialect.go" {
			continue
		}
		src, err := os.ReadFile(f)
		okErr(t, err)
		if strings.Contains(string(src), "migrate.DetectDialect(") {
			t.Errorf("%s probes dialect per call; use storeDialect", f)
		}
	}
}

// ─── schema folding, mixed-case, qualified tables & SQL init ────────────────

var testTwoFAKey = EntityTwoFAStoreConfig{EncryptionKey: []byte("0123456789abcdef0123456789abcdef")}

func noCaseKeptTable(t *testing.T, db *sql.DB, table string) {
	t.Helper()
	if migrate.DetectDialect(db) != migrate.DialectPostgres {
		return
	}
	if n := countRows(t, db, "information_schema.tables WHERE table_schema = current_schema() AND table_name = $1", table); n > 0 {
		t.Fatalf("EnsureSchema created case-kept %q beside migrated table", table)
	}
}

func forMixedCaseAuth(t *testing.T, ents []*entity.Entity, fn func(*testing.T, *sql.DB)) {
	run := func(t *testing.T, db *sql.DB) {
		for _, ent := range ents {
			okErr(t, migrate.MigrateEntity(db, ent))
		}
		fn(t, db)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func wantRefusal(t *testing.T, label string, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: EnsureSchema = nil, want refusal naming %q", label, parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("%s: refusal %q does not name %q", label, err, p)
		}
	}
}

func TestEnsureSchemaTwiceMixedCaseColumns(t *testing.T) {
	forMixedCaseAuth(t, nil, func(t *testing.T, db *sql.DB) {
		fm := DefaultUserFieldMap()
		fm.Name, fm.EmailVerified = "DisplayName", "EmailVerified"
		for range 2 {
			okErr(t, NewEntityUserStore(db, "people", fm).EnsureSchema(context.Background()))
		}
	})
}

func TestRefusesCaseKeptColumns(t *testing.T) {
	db, ctx := pgtest.DB(t), context.Background()
	fm := DefaultUserFieldMap()
	fm.PasswordHash = "PasswordHash"
	cols := ` (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, "PasswordHash" TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`
	pgExec(t, db, `CREATE TABLE members`+cols)
	pgExec(t, db, `CREATE TABLE "Crew"`+cols)
	wantRefusal(t, "members", NewEntityUserStore(db, "members", fm).EnsureSchema(ctx), `RENAME COLUMN "PasswordHash" TO "passwordhash"`)
	wantRefusal(t, "Crew", NewEntityUserStore(db, "Crew", fm).EnsureSchema(ctx), `RENAME TO "crew"`, `RENAME COLUMN "PasswordHash" TO "passwordhash"`)
}

func TestRefusesLiteralDottedTable(t *testing.T) {
	db := pgtest.DB(t)
	q := pgtest.SideSchema(t, db, "_q")
	for _, name := range []string{q + ".TwoFA", q + ".twofa_low"} {
		pgExec(t, db, `CREATE TABLE "`+name+`" (user_id TEXT PRIMARY KEY)`)
		pgExec(t, db, `INSERT INTO "`+name+`" (user_id) VALUES ('u1')`)
		store, err := NewEntityTwoFAStore(db, name, testTwoFAKey)
		okErr(t, err)
		wantRefusal(t, name, store.EnsureSchema(context.Background()), `"`+name+`"`)
	}
}

func TestQualifiedTableIndexes(t *testing.T) {
	db := pgtest.DB(t)
	q := pgtest.SideSchema(t, db, "_q")
	pk, err := NewSQLPasskeyStore(db, q+".Passkeys")
	okErr(t, err)
	ensureSchemas(t, NewEntityUserStore(db, q+".Members"), NewEntitySessionStore(db, q+".Sessions"), pk)
	if n := countRows(t, db, "pg_indexes WHERE schemaname = $1 AND indexname NOT LIKE '%pkey' AND indexname NOT LIKE '%key'", q); n != 5 {
		t.Fatalf("store indexes in %s = %d, want 5", q, n)
	}
}

func TestQualifiedLegacyBoolUpgrade(t *testing.T) {
	db := pgtest.DB(t)
	q := pgtest.SideSchema(t, db, "_q")
	pgExec(t, db, `CREATE TABLE `+q+`.members (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set INTEGER NOT NULL DEFAULT 0)`)
	ensureSchemas(t, NewEntityUserStore(db, q+".Members"))
	var typ string
	if err := db.QueryRow(`SELECT data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'members' AND column_name = 'password_set'`, q).Scan(&typ); err != nil || typ != "boolean" {
		t.Fatalf("password_set is %q (%v), want boolean", typ, err)
	}
}

func checkFoldTokenStores(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	pk, err := NewSQLPasskeyStore(db, "Passkeys")
	okErr(t, err)
	ensureSchemas(t, pk)
	okErr(t, pk.AddPasskey(ctx, PasskeyCredential{ID: []byte("k1"), UserID: "u1", PublicKey: []byte("pk"), Algorithm: -7, CreatedAt: time.Now()}, 20))
	if n := countRows(t, db, "Passkeys"); n != 1 {
		t.Fatalf("Passkeys rows = %d, want 1", n)
	}
	noCaseKeptTable(t, db, "Passkeys")
	ml, err := NewSQLMagicLinkTokenStore(db, "MagicTokens")
	okErr(t, err)
	_, err = ml.CreateToken(ctx, "a@x.test", time.Hour)
	okErr(t, err)
	if n := countRows(t, db, "MagicTokens"); n != 1 {
		t.Fatalf("MagicTokens rows = %d, want 1", n)
	}
	noCaseKeptTable(t, db, "MagicTokens")
}

func checkFoldCaseKeptTokenRefusal(t *testing.T, db *sql.DB) {
	t.Helper()
	if migrate.DetectDialect(db) != migrate.DialectPostgres {
		return
	}
	pgExec(t, db, `CREATE TABLE "OldPasskeys" (id TEXT PRIMARY KEY)`)
	pgExec(t, db, `CREATE TABLE "OldTokens" (token TEXT PRIMARY KEY)`)
	old, err := NewSQLPasskeyStore(db, "OldPasskeys")
	if err == nil {
		err = old.EnsureSchema(context.Background())
	}
	wantRefusal(t, "OldPasskeys", err, "upper case kept")
	_, err = NewSQLMagicLinkTokenStore(db, "OldTokens")
	wantRefusal(t, "OldTokens", err, "upper case kept")
}

func TestTokenStoresFoldTable(t *testing.T) {
	forMixedCaseAuth(t, nil, func(t *testing.T, db *sql.DB) {
		checkFoldTokenStores(t, db)
		checkFoldCaseKeptTokenRefusal(t, db)
	})
}

func TestRenameAdviceQuotesTarget(t *testing.T) {
	db := pgtest.DB(t)
	pgExec(t, db, `CREATE TABLE "Order" (user_id TEXT PRIMARY KEY)`)
	store, err := NewEntityTwoFAStore(db, "Order", testTwoFAKey)
	okErr(t, err)
	wantRefusal(t, "Order", store.EnsureSchema(context.Background()), `ALTER TABLE "Order" RENAME TO "order"`)
}

func TestSQLStoresRefuseCaseKeptTable(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		older string
		open  func(*sql.DB) error
	}{
		{"Tokens", func(db *sql.DB) error {
			_, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{Table: "Tokens", EncryptionKey: []byte("k")})
			return err
		}},
		{"ApiTokens", func(db *sql.DB) error { _, err := NewSQLAPITokenStore(db, WithAPITokenTable("ApiTokens")); return err }},
		{"Robots", func(db *sql.DB) error {
			_, err := NewSQLServiceAccountStore(db, WithServiceAccountTable("Robots"))
			return err
		}},
		{"Limits", func(db *sql.DB) error { return NewSQLRateLimitStore(db, "Limits").EnsureSchema(ctx) }},
		{"Limits_attempts", func(db *sql.DB) error { return NewSQLRateLimitStore(db, "Limits").EnsureSchema(ctx) }},
	} {
		t.Run(tc.older, func(t *testing.T) {
			db := pgtest.DB(t)
			pgExec(t, db, `CREATE TABLE "`+tc.older+`" (id TEXT PRIMARY KEY)`)
			wantRefusal(t, tc.older, tc.open(db), `RENAME TO "`+strings.ToLower(tc.older)+`"`)
		})
	}
}

func checkMixedCaseUserProfile(t *testing.T, store *EntityUserStore, id string) {
	t.Helper()
	ctx := context.Background()
	_, _, err := store.FindByEmail(ctx, "a@mc.test")
	okErr(t, err)
	_, err = store.FindByID(ctx, id)
	okErr(t, err)
	if _, n, err := store.ListUsers(ctx, ListUsersOptions{}); err != nil || n != 1 {
		t.Fatalf("ListUsers = %d, %v", n, err)
	}
	okErr(t, store.UpdateRoles(ctx, id, []string{"admin"}))
	okErr(t, store.SetUserName(ctx, id, "Ann"))
	if name, err := store.UserName(ctx, id); err != nil || name != "Ann" {
		t.Fatalf("UserName = %q, %v", name, err)
	}
	okErr(t, store.MarkEmailVerified(ctx, id))
	if ok, err := store.IsEmailVerified(ctx, id); err != nil || !ok {
		t.Fatalf("IsEmailVerified = %v, %v", ok, err)
	}
	okErr(t, store.SetPassword(ctx, id, "hash2"))
	if ok, err := store.HasPassword(ctx, id); err != nil || !ok {
		t.Fatalf("HasPassword = %v, %v", ok, err)
	}
}

func checkMixedCaseUserOAuth(t *testing.T, store *EntityUserStore, id string) {
	t.Helper()
	ctx := context.Background()
	okErr(t, store.LinkOAuth(ctx, id, "github", "gh-1"))
	_, err := store.FindByOAuth(ctx, "github", "gh-1")
	okErr(t, err)
	if accts, err := store.ListAccounts(ctx, id); err != nil || len(accts) != 1 {
		t.Fatalf("ListAccounts = %v, %v", accts, err)
	}
	if n, err := store.countLinksForProvider(ctx, "github", "gh-1"); err != nil || n != 1 {
		t.Fatalf("countLinksForProvider = %d, %v", n, err)
	}
	if out, err := store.UnlinkOAuthGuarded(ctx, id, "github"); err != nil || out != UnlinkRemoved {
		t.Fatalf("UnlinkOAuthGuarded = %v, %v", out, err)
	}
	okErr(t, store.LinkOAuth(ctx, id, "gitlab", "gl-1"))
	okErr(t, store.UnlinkOAuth(ctx, id, "gitlab"))
	if _, err := store.FindByOAuth(ctx, "gitlab", "gl-1"); err == nil {
		t.Fatal("FindByOAuth found removed link")
	}
	okErr(t, store.ClearPassword(ctx, id))
}

func TestMixedCaseUserStore(t *testing.T) {
	members := entity.Define("Members", entity.EntityConfig{
		Table: "Members",
		Fields: []schema.Field{
			{Name: "Email", Type: schema.String, Required: true, Unique: true},
			{Name: "PasswordHash", Type: schema.String, Required: true},
			{Name: "Roles", Type: schema.String, Default: `["user"]`},
			{Name: "PasswordSet", Type: schema.Bool, Default: "false"},
			{Name: "EmailVerified", Type: schema.Bool, Default: "false"},
			{Name: "DisplayName", Type: schema.String, Default: ""},
		},
	}.WithTimestamps(false))
	fm := UserFieldMap{
		ID: "id", Email: "Email", PasswordHash: "PasswordHash", Roles: "Roles",
		PasswordSet: "PasswordSet", EmailVerified: "EmailVerified", Name: "DisplayName",
	}
	forMixedCaseAuth(t, []*entity.Entity{members}, func(t *testing.T, db *sql.DB) {
		store := NewEntityUserStore(db, "Members", fm)
		ensureSchemas(t, store)
		noCaseKeptTable(t, db, "Members")
		noCaseKeptTable(t, db, "Members_oauth_links")
		u, err := store.CreateUser(context.Background(), "a@mc.test", "hash", []string{"user"})
		okErr(t, err)
		if n := countRows(t, db, "Members"); n != 1 {
			t.Fatalf("Members rows = %d, want 1", n)
		}
		checkMixedCaseUserProfile(t, store, u.GetID())
		checkMixedCaseUserOAuth(t, store, u.GetID())
	})
}

func TestMixedCaseSessionStore(t *testing.T) {
	sessions := entity.Define("AuthSessions", entity.EntityConfig{Table: "AuthSessions", Fields: SessionEntityFields()}.WithTimestamps(false))
	forMixedCaseAuth(t, []*entity.Entity{sessions}, func(t *testing.T, db *sql.DB) {
		ctx, store := context.Background(), NewEntitySessionStore(db, "AuthSessions")
		ensureSchemas(t, store)
		noCaseKeptTable(t, db, "AuthSessions")
		s, err := store.Create(ctx, "u1", time.Hour)
		okErr(t, err)
		if n := countRows(t, db, "AuthSessions"); n != 1 {
			t.Fatalf("AuthSessions rows = %d, want 1", n)
		}
		okErr(t, store.MarkTwoFactorVerified(ctx, s.Token))
		if got, err := store.Get(ctx, s.Token); err != nil || !got.TwoFactorVerified {
			t.Fatalf("Get = %+v, %v", got, err)
		}
		_, err = store.Cleanup(ctx)
		okErr(t, err)
	})
}

func checkMixedCaseTwoFA(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	store, err := NewEntityTwoFAStore(db, "AuthTwoFA", testTwoFAKey)
	okErr(t, err)
	ensureSchemas(t, store)
	noCaseKeptTable(t, db, "AuthTwoFA")
	st := &TwoFAState{Enabled: true, Secret: "JBSWY3DPEHPK3PXP", Verified: true}
	okErr(t, store.SetTwoFA(ctx, "u1", st))
	if n := countRows(t, db, "AuthTwoFA"); n != 1 {
		t.Fatalf("AuthTwoFA rows = %d, want 1", n)
	}
	got, err := store.GetTwoFA(ctx, "u1")
	if err != nil || got == nil || !got.Enabled {
		t.Fatalf("GetTwoFA = %+v, %v", got, err)
	}
	next := *got
	next.LastUsedStep = 7
	if ok, err := store.CompareAndSwapTwoFA(ctx, "u1", got, &next); err != nil || !ok {
		t.Fatalf("CAS = %v, %v", ok, err)
	}
	if ok, err := store.CompareAndSwapTwoFA(ctx, "u2", nil, st); err != nil || !ok {
		t.Fatalf("CAS from absent = %v, %v", ok, err)
	}
	okErr(t, store.DeleteTwoFA(ctx, "u1"))
}

func TestMixedCaseTwoFAStore(t *testing.T) {
	twofa := entity.Define("AuthTwoFA", entity.EntityConfig{Table: "AuthTwoFA", PrimaryKey: []string{"user_id"}, Fields: TwoFAEntityFields()}.WithTimestamps(false))
	forMixedCaseAuth(t, []*entity.Entity{twofa}, checkMixedCaseTwoFA)
}

func TestMixedCaseLegacyBoolUpgrade(t *testing.T) {
	forMixedCaseAuth(t, nil, func(t *testing.T, db *sql.DB) {
		pgExec(t, db, `CREATE TABLE LegacyMembers (id TEXT PRIMARY KEY, Email TEXT UNIQUE NOT NULL, PasswordHash TEXT NOT NULL DEFAULT '', Roles TEXT NOT NULL DEFAULT '[]', PasswordSet INTEGER NOT NULL DEFAULT 0)`)
		store := NewEntityUserStore(db, "LegacyMembers", UserFieldMap{ID: "id", Email: "Email", PasswordHash: "PasswordHash", Roles: "Roles", PasswordSet: "PasswordSet"})
		ensureSchemas(t, store)
		_, err := store.CreateUser(context.Background(), "b@mc.test", "hash", nil)
		okErr(t, err)
	})
}

func TestMixedCaseRefusesCaseKeptTable(t *testing.T) {
	forMixedCaseAuth(t, nil, func(t *testing.T, db *sql.DB) {
		if migrate.DetectDialect(db) != migrate.DialectPostgres {
			t.Skip("SQLite names one table for both spellings")
		}
		ctx := context.Background()
		for _, ddl := range []string{
			`CREATE TABLE "OldMembers" (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`,
			`CREATE TABLE "OldSessions" (id TEXT NOT NULL, token TEXT UNIQUE NOT NULL, user_id TEXT NOT NULL, created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP NOT NULL, two_factor_verified BOOLEAN NOT NULL DEFAULT FALSE, pending_two_factor BOOLEAN NOT NULL DEFAULT FALSE)`,
			`CREATE TABLE "OldTwoFA" (user_id TEXT PRIMARY KEY)`,
			`CREATE TABLE "LinkMembers_oauth_links" (provider TEXT NOT NULL, provider_id TEXT NOT NULL, user_id TEXT NOT NULL)`,
		} {
			pgExec(t, db, ddl)
		}
		twofa, err := NewEntityTwoFAStore(db, "OldTwoFA", testTwoFAKey)
		okErr(t, err)
		for name, ensure := range map[string]func(context.Context) error{
			"users": NewEntityUserStore(db, "OldMembers").EnsureSchema, "links": NewEntityUserStore(db, "LinkMembers").EnsureSchema,
			"sessions": NewEntitySessionStore(db, "OldSessions").EnsureSchema, "twofa": twofa.EnsureSchema,
		} {
			wantRefusal(t, name, ensure(ctx), "upper case kept")
		}
	})
}

func TestSQLiteQualifiedTableIndexes(t *testing.T) {
	ctx := context.Background()
	for _, s := range []struct {
		name, index string
		ensure      func(*sql.DB) error
	}{
		{"user", "members_oauth_links_user_idx", func(db *sql.DB) error { return NewEntityUserStore(db, "main.members").EnsureSchema(ctx) }},
		{"session", "idx_sessions_expires", func(db *sql.DB) error { return NewEntitySessionStore(db, "main.sessions").EnsureSchema(ctx) }},
		{"passkey", "passkeys_user_id", func(db *sql.DB) error {
			pk, err := NewSQLPasskeyStore(db, "main.passkeys")
			if err != nil {
				return err
			}
			return pk.EnsureSchema(ctx)
		}},
		{"rate limit", "rl_attempts_key_time", func(db *sql.DB) error { return NewSQLRateLimitStore(db, "main.rl").EnsureSchema(ctx) }},
		{"api token", "tokens_owner_idx", func(db *sql.DB) error {
			_, err := NewSQLAPITokenStore(db, WithAPITokenTable("main.tokens"))
			return err
		}},
	} {
		t.Run(s.name, func(t *testing.T) {
			db := sqltest.OpenMemory(t)
			okErr(t, s.ensure(db))
			if n := countRows(t, db, "sqlite_master WHERE type = 'index' AND name = ?", s.index); n != 1 {
				t.Fatalf("index %s count = %d, want 1", s.index, n)
			}
		})
	}
}

func checkSQLMachineStoreInit(t *testing.T, ctor, kind, def string, open func(*sql.DB, string) error) {
	t.Helper()
	if err := open(nil, ""); err == nil || err.Error() != "auth: "+ctor+": db is nil" {
		t.Fatalf("nil db: %v", err)
	}
	db := sqltest.OpenMemory(t)
	if err := open(db, "bad;table"); err == nil || !strings.HasPrefix(err.Error(), "auth: "+kind+" table \"bad;table\":") {
		t.Fatalf("unsafe table: %v", err)
	}
	for _, table := range []string{"", "custom_" + strings.ReplaceAll(kind, "-", "_")} {
		okErr(t, open(db, table))
		want := table
		if want == "" {
			want = def
		}
		if n := countRows(t, db, "sqlite_master WHERE type = 'table' AND name = ?", want); n != 1 {
			t.Fatalf("table %q: count %d, want 1", want, n)
		}
	}
}

func TestSQLMachineStoresShareInit(t *testing.T) {
	for _, tc := range []struct {
		ctor, kind, def string
		open            func(*sql.DB, string) error
	}{
		{"NewSQLAPITokenStore", "api-token", "auth_api_tokens", func(db *sql.DB, table string) error {
			if table == "" {
				_, err := NewSQLAPITokenStore(db)
				return err
			}
			_, err := NewSQLAPITokenStore(db, WithAPITokenTable(table))
			return err
		}},
		{"NewSQLServiceAccountStore", "service-account", "auth_service_accounts", func(db *sql.DB, table string) error {
			if table == "" {
				_, err := NewSQLServiceAccountStore(db)
				return err
			}
			_, err := NewSQLServiceAccountStore(db, WithServiceAccountTable(table))
			return err
		}},
	} {
		t.Run(tc.ctor, func(t *testing.T) { checkSQLMachineStoreInit(t, tc.ctor, tc.kind, tc.def, tc.open) })
	}
}

func TestParseRolesAndCoerceTime(t *testing.T) {
	for in, want := range map[string][]string{
		"": {"user"}, `["admin","editor"]`: {"admin", "editor"}, "[]": {}, "admin, editor ,,": {"admin", "editor"}, " , ": {"user"}, "admin": {"admin"},
	} {
		if got := parseRoles(in); !slices.Equal(got, want) {
			t.Errorf("parseRoles(%q) = %q, want %q", in, got, want)
		}
	}
	at := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, c := range map[string]struct {
		src  any
		want time.Time
	}{
		"time":           {at, at},
		"pointer":        {&at, at},
		"nil pointer":    {(*time.Time)(nil), time.Time{}},
		"sqlite string":  {"2024-01-02 03:04:05", at},
		"rfc3339 bytes":  {[]byte("2024-01-02T03:04:05Z"), at},
		"nil":            {nil, time.Time{}},
		"number":         {int64(1704164645), time.Time{}},
		"unparsed bytes": {[]byte("yesterday"), time.Time{}},
	} {
		if got := coerceTime(c.src); !got.Equal(c.want) {
			t.Errorf("coerceTime(%s) = %v, want %v", name, got, c.want)
		}
	}
}
