package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type roleWriteCounter struct {
	UserStore
	writes int
}

func (store *roleWriteCounter) UpdateRoles(context.Context, string, []string) error {
	store.writes++
	return nil
}

func TestRoleIDsRefuseUnstorableText(t *testing.T) {
	database := setupTestDB(t)
	t.Cleanup(func() { database.Close() })
	store := NewEntityUserStore(database, "users")
	for _, invalid := range []string{"id\x00tail", "id\xff", "id\xe2\x82"} {
		if _, err := database.Exec(`INSERT INTO users (id, email, password_hash, roles) VALUES (?, ?, '', '["user"]')`, invalid, invalid+"@example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.FindByID(t.Context(), invalid); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("FindByID accepted unstorable %q: %v", invalid, err)
		}
		if err := store.UpdateRoles(t.Context(), invalid, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("UpdateRoles accepted unstorable %q: %v", invalid, err)
		}
		var roles string
		if err := database.QueryRow(`SELECT roles FROM users WHERE id = ?`, invalid).Scan(&roles); err != nil || roles != `["user"]` {
			t.Errorf("unstorable ID changed roles to %q: %v", roles, err)
		}
	}
	counter := &roleWriteCounter{UserStore: newMemoryUserStore()}
	manager := New(AuthConfig{UserStore: counter})
	for _, invalid := range []string{"id\x00tail", "id\xff", "id\xe2\x82"} {
		if err := manager.SetUserRoles(t.Context(), invalid, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("manager accepted unstorable %q: %v", invalid, err)
		}
	}
	if counter.writes != 0 {
		t.Errorf("manager forwarded %d unstorable IDs", counter.writes)
	}
	if _, err := database.Exec(`INSERT INTO users (id, email, password_hash) VALUES (' padded ', 'valid@example.com', '')`); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateRoles(t.Context(), " padded ", []string{"admin"}); err != nil {
		t.Fatalf("exact padded ID refused: %v", err)
	}
	if _, err := store.FindByID(t.Context(), "padded"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("lookup trimmed an ID: %v", err)
	}
}

// Property: EntityUserStore hides soft-deleted rows and refuses unstorable
// user IDs across UpdateRoles, SetUserRoles, UserName, and SetUserName.
func TestSoftDeletedAndBadIDStoreRefused(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]',
		password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	users := NewEntityUserStore(db, "users")
	sink := &recordingSink{}
	mgr := New(AuthConfig{
		JWTSecret: "store-softdelete-secret", UserStore: users, DevMode: true, AuditSink: sink,
	})
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	u := seedUser(t, users, "alice@example.com", "supersecret123")
	if err := users.SetUserName(ctx, u.GetID(), "Alice"); err != nil {
		t.Fatalf("happy SetUserName: %v", err)
	}
	if got, err := users.UserName(ctx, u.GetID()); err != nil || got != "Alice" {
		t.Fatalf("happy UserName = %q, %v", got, err)
	}
	if _, err := db.Exec(`UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), u.GetID()); err != nil {
		t.Fatal(err)
	}
	assertSoftDeletedStoreRefused(t, users, mgr, sink, u.GetID())
	for _, invalid := range []string{"id\x00tail", "id\xff"} {
		if _, err := db.Exec(`INSERT INTO users (id, email, password_hash, name) VALUES (?, ?, '', 'Raw')`, invalid, invalid+"@example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := users.UserName(ctx, invalid); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("SECURITY: [unstorable-name] UserName accepted unstorable %q: %v", invalid, err)
		}
		if err := users.SetUserName(ctx, invalid, "Changed"); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("SECURITY: [unstorable-name] SetUserName accepted unstorable %q: %v", invalid, err)
		}
	}
}

func assertSoftDeletedStoreRefused(t *testing.T, users *EntityUserStore, mgr *AuthManager, sink *recordingSink, id string) {
	t.Helper()
	ctx := context.Background()
	if err := users.UpdateRoles(ctx, id, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] UpdateRoles on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if err := mgr.SetUserRoles(ctx, id, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] SetUserRoles on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if len(sink.findByKindAll("roles.updated")) != 0 {
		t.Errorf("SECURITY: [softdelete-store] SetUserRoles emitted roles.updated for soft-deleted user")
	}
	if got, err := users.UserName(ctx, id); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] UserName on soft-deleted user = %q, %v; want ErrUserNotFound", got, err)
	}
	if err := users.SetUserName(ctx, id, "Mallory"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] SetUserName on soft-deleted user = %v, want ErrUserNotFound", err)
	}
}
