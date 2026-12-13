package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// With Scope.SoftDelete on the users entity, CRUD delete only stamps
// deleted_at, and the auth store queried by id or email alone: the trashed
// account still signed in, and its sessions, API tokens and JWTs kept
// working (2026-10-27 A29). AutoMigrate creates the entity's table, with
// deleted_at, before the auth battery's EnsureSchema runs; the store sees
// the column there and stops resolving a trashed row.
func TestSoftDeletedUserCannotSignIn(t *testing.T) {
	db := sqltest.OpenMemory(t)
	// The table AutoMigrate makes for a soft-deleting users entity.
	if _, err := db.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]',
		password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`); err != nil {
		t.Fatalf("create users: %v", err)
	}
	users := NewEntityUserStore(db, "users")
	mgr := initAuthManager(t, AuthConfig{
		JWTSecret:     "softdelete-test-secret",
		SessionTTL:    time.Hour,
		SessionCookie: "session_id",
		UserStore:     users,
		SessionStore:  NewEntitySessionStore(db, "sessions"),
	}, NewCorePlugin())
	ctx := context.Background()
	u := seedUser(t, users, "gone@example.com", "securepass123")
	r := mountRoutes(mgr)

	login := func() *httptest.ResponseRecorder {
		return postAuthJSON(r, "/auth/login", map[string]string{"email": "gone@example.com", "password": "securepass123"}, "application/json")
	}
	me := func(session string) int {
		req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: session})
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr.Code
	}
	rr := login()
	if rr.Code != http.StatusOK {
		t.Fatalf("setup: login = %d (body=%s)", rr.Code, rr.Body.String())
	}
	session := mintedSession(rr)
	if code := me(session); code != http.StatusOK {
		t.Fatalf("setup: /auth/me = %d", code)
	}

	// CRUD's soft delete.
	if _, err := db.Exec(`UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), u.GetID()); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if _, err := users.FindByID(ctx, u.GetID()); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: FindByID of a trashed user = %v, want ErrUserNotFound", err)
	}
	if _, _, err := users.FindByEmail(ctx, "gone@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: FindByEmail of a trashed user = %v, want ErrUserNotFound", err)
	}
	if list, total, err := users.ListUsers(ctx, ListUsersOptions{Limit: 10}); err != nil || len(list) != 0 || total != 0 {
		t.Errorf("ListUsers with only a trashed user = %d rows, total %d, err %v; want none", len(list), total, err)
	}
	if rr := login(); rr.Code == http.StatusOK {
		t.Error("SECURITY: a trashed user signed in with their password")
	}
	if code := me(session); code == http.StatusOK {
		t.Error("SECURITY: a trashed user's existing session still resolves")
	}

	// Restoring the row brings the account back.
	if _, err := db.Exec(`UPDATE users SET deleted_at = NULL WHERE id = ?`, u.GetID()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := users.FindByID(ctx, u.GetID()); err != nil {
		t.Errorf("FindByID after restore: %v", err)
	}
	if rr := login(); rr.Code != http.StatusOK {
		t.Errorf("login after restore = %d", rr.Code)
	}
}

// A manager initialized before the app's Start runs its EnsureSchema first,
// so on a first boot deleted_at arrives after the store read the table.
// The trashed account must stop resolving once the column exists.
func TestSoftDeleteSeenAfterLateMigrate(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	usersEntity := UserEntityConfig()
	usersEntity.Scope = &entity.ScopeConfig{SoftDelete: true}
	app := framework.NewApp(framework.WithDB(db))
	app.Entity("users", usersEntity)
	users := NewEntityUserStore(db, "users")
	users.reprobeEvery = 0 // read the table for deleted_at on every lookup
	mgr := initAuthManager(t, AuthConfig{
		JWTSecret: "softdelete-first-boot", SessionTTL: time.Hour, SessionCookie: "session_id",
		UserStore: users, SessionStore: NewEntitySessionStore(db, "sessions"),
	}, NewCorePlugin())
	// What Start does after a manager was initialized: it migrates.
	if err := framework.AutoMigratePlanContext(ctx, db, app.MigrationPlan()); err != nil {
		t.Fatal(err)
	}
	seedUser(t, users, "gone@example.com", "securepass123")
	r := mountRoutes(mgr)
	credentials := map[string]string{"email": "gone@example.com", "password": "securepass123"}
	rr := postAuthJSON(r, "/auth/login", credentials, "application/json")
	if rr.Code != http.StatusOK {
		t.Fatalf("setup: login before the delete = %d (%s)", rr.Code, rr.Body)
	}
	session := mintedSession(rr)
	if _, err := db.Exec(`UPDATE users SET deleted_at = ? WHERE email = ?`, time.Now().UTC(), "gone@example.com"); err != nil {
		t.Fatal(err)
	}
	if rr := postAuthJSON(r, "/auth/login", credentials, "application/json"); rr.Code == http.StatusOK {
		t.Errorf("SECURITY: a soft-deleted user signed in on a process that ensured its schema before Start added deleted_at (%d)", rr.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: session})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Errorf("SECURITY: a soft-deleted user's session still resolves on that process (%d)", rec.Code)
	}
}

// The filter only turns on. Two reads of the table can overlap a migration:
// one starts before deleted_at exists and ends after another found it. That
// late read must not switch the filter off again.
func TestSoftDeleteFilterNeverTurnsOff(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]',
		password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`); err != nil {
		t.Fatalf("create users: %v", err)
	}
	users := NewEntityUserStore(db, "users")
	seedUser(t, users, "gone@example.com", "securepass123")
	if _, err := db.Exec(`UPDATE users SET deleted_at = ? WHERE email = ?`, time.Now().UTC(), "gone@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := users.FindByEmail(ctx, "gone@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("setup: a trashed user was found while the column exists: %v", err)
	}
	// The read that began before the migration ends after it.
	users.noteDeleted(false)
	if _, _, err := users.FindByEmail(ctx, "gone@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("SECURITY: a stale read of the table switched the soft-delete filter off: %v", err)
	}
}

// The Postgres catalog probe finds the column the same way PRAGMA does.
func TestSoftDeletedUserHiddenPostgres(t *testing.T) {
	db := openPGForBattery(t)
	if _, err := db.Exec(`ALTER TABLE users ADD COLUMN deleted_at TIMESTAMPTZ`); err != nil {
		t.Fatalf("add deleted_at: %v", err)
	}
	users := NewEntityUserStore(db, "users")
	ctx := context.Background()
	if err := users.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	u, err := users.CreateUser(ctx, "gone@example.com", "x", []string{"user"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := db.Exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, u.GetID()); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if _, err := users.FindByID(ctx, u.GetID()); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: FindByID of a trashed user on Postgres = %v, want ErrUserNotFound", err)
	}
	if _, _, err := users.FindByEmail(ctx, "gone@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: FindByEmail of a trashed user on Postgres = %v, want ErrUserNotFound", err)
	}
}
