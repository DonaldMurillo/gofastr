package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestCreateUserTxFollowsItsTransaction(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	store, ctx := NewEntityUserStore(db, "users"), context.Background()
	create := func(end func(*sql.Tx) error) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, created := store.CreateUserNoPasswordTx(ctx, tx, "new@test.com", []string{"client"})
		if err := end(tx); err != nil {
			t.Fatal(err)
		}
		return created
	}
	if err := create((*sql.Tx).Rollback); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.FindByEmail(ctx, "new@test.com"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("after a rollback: %v, want ErrUserNotFound", err)
	}
	if err := create((*sql.Tx).Commit); err != nil {
		t.Fatal(err)
	}
	u, _, err := store.FindByEmail(ctx, "new@test.com")
	if err != nil {
		t.Fatal(err)
	}
	if has, err := store.HasPassword(ctx, u.GetID()); err != nil || has {
		t.Fatalf("HasPassword = %v, %v, want false", has, err)
	}
	if err := create((*sql.Tx).Rollback); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("second account with one address: %v, want ErrEmailTaken", err)
	}
}

// deleteUserRig is an account with a live session and a provider link, on the stores' own schema.
func deleteUserRig(t *testing.T) (*sql.DB, *EntityUserStore, User, *http.Cookie, http.Handler) {
	t.Helper()
	db, ctx := sqltest.OpenMemory(t), context.Background()
	store, sessions := NewEntityUserStore(db, "accounts"), NewEntitySessionStore(db, "account_sessions")
	mgr := New(AuthConfig{JWTSecret: "delete-user-test-secret", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: store, SessionStore: sessions})
	if err := errors.Join(store.EnsureSchema(ctx), sessions.EnsureSchema(ctx)); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUserNoPassword(ctx, "leaving@test.com", []string{"client"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LinkOAuth(ctx, u.GetID(), "github", "gh-1"); err != nil {
		t.Fatal(err)
	}
	sess, err := sessions.Create(ctx, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	who := SessionMiddleware(mgr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := SessionFrom(r.Context()); ok {
			_, _ = w.Write([]byte(u.GetID()))
		}
	}))
	return db, store, u, &http.Cookie{Name: "session_id", Value: sess.Token}, who
}

func signedInAs(h http.Handler, c *http.Cookie) string {
	req, rec := httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder()
	req.AddCookie(c)
	h.ServeHTTP(rec, req)
	return rec.Body.String()
}

func deleteUser(t *testing.T, db *sql.DB, store *EntityUserStore, id string, end func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deleted := store.DeleteUserTx(context.Background(), tx, id)
	if err := end(tx); err != nil {
		t.Fatal(err)
	}
	return deleted
}

func TestDeleteUserTxEndsAccess(t *testing.T) {
	db, store, u, cookie, who := deleteUserRig(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE audit_log (actor_id TEXT); INSERT INTO audit_log VALUES ('` + u.GetID() + `')`); err != nil {
		t.Fatal(err)
	}
	if got := signedInAs(who, cookie); got != u.GetID() {
		t.Fatalf("before: signed in as %q, want %q", got, u.GetID())
	}
	if err := deleteUser(t, db, store, u.GetID(), (*sql.Tx).Commit); err != nil {
		t.Fatal(err)
	}
	if got := signedInAs(who, cookie); got != "" {
		t.Fatalf("after: the old session signs in as %q", got)
	}
	if _, err := store.FindByOAuth(ctx, "github", "gh-1"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("provider link after: %v, want ErrUserNotFound", err)
	}
	var links int
	if err := db.QueryRow(`SELECT COUNT(*) FROM accounts_oauth_links`).Scan(&links); err != nil || links != 0 {
		t.Fatalf("provider link rows left = %d, %v, want 0", links, err)
	}
	var kept int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE actor_id = $1`, u.GetID()).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("audit rows kept = %d, %v, want 1", kept, err)
	}
	again, err := store.CreateUserNoPassword(ctx, "leaving@test.com", []string{"client"})
	if err != nil {
		t.Fatalf("invite again: %v", err)
	}
	if err := store.LinkOAuth(ctx, again.GetID(), "github", "gh-1"); err != nil {
		t.Fatalf("link the same provider account again: %v", err)
	}
	if got := signedInAs(who, cookie); got != "" {
		t.Fatalf("the old session came back as %q", got)
	}
	if err := deleteUser(t, db, store, "nobody", (*sql.Tx).Rollback); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("unknown id: %v, want ErrUserNotFound", err)
	}
}

func TestDeleteUserTxFollowsItsTransaction(t *testing.T) {
	db, store, u, cookie, who := deleteUserRig(t)
	if err := deleteUser(t, db, store, u.GetID(), (*sql.Tx).Rollback); err != nil {
		t.Fatal(err)
	}
	if got := signedInAs(who, cookie); got != u.GetID() {
		t.Fatalf("after a rollback: signed in as %q, want %q", got, u.GetID())
	}
	if _, err := store.FindByOAuth(context.Background(), "github", "gh-1"); err != nil {
		t.Fatalf("provider link after a rollback: %v", err)
	}
}

func changeEmail(t *testing.T, db *sql.DB, store *EntityUserStore, id, email string, end func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	changed := store.ChangeEmailTx(context.Background(), tx, id, email)
	if err := end(tx); err != nil {
		t.Fatal(err)
	}
	return changed
}

func TestChangeEmailTxMovesTheAccount(t *testing.T) {
	db, store, u, cookie, who := deleteUserRig(t)
	ctx := context.Background()
	if err := changeEmail(t, db, store, u.GetID(), "undone@test.com", (*sql.Tx).Rollback); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.FindByEmail(ctx, "leaving@test.com"); err != nil {
		t.Fatalf("after a rollback the old address is gone: %v", err)
	}
	if err := changeEmail(t, db, store, u.GetID(), "moved@test.com", (*sql.Tx).Commit); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.FindByEmail(ctx, "leaving@test.com"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("the old address still signs in: %v", err)
	}
	moved, _, err := store.FindByEmail(ctx, "moved@test.com")
	if err != nil || moved.GetID() != u.GetID() {
		t.Fatalf("the new address finds %v, %v", moved, err)
	}
	if ok, err := store.IsEmailVerified(ctx, u.GetID()); err != nil || !ok {
		t.Fatalf("verified = %v, %v", ok, err)
	}
	if got := signedInAs(who, cookie); got != u.GetID() {
		t.Fatalf("the open session signs in as %q", got)
	}
}

func TestChangeEmailTxRefuses(t *testing.T) {
	db, store, u, _, _ := deleteUserRig(t)
	if _, err := store.CreateUserNoPassword(context.Background(), "taken@test.com", nil); err != nil {
		t.Fatal(err)
	}
	if err := changeEmail(t, db, store, u.GetID(), "taken@test.com", (*sql.Tx).Rollback); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("another account's address: %v, want ErrEmailTaken", err)
	}
	if err := changeEmail(t, db, store, "nobody", "new@test.com", (*sql.Tx).Rollback); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown id: %v, want ErrUserNotFound", err)
	}
	if _, err := db.Exec(`ALTER TABLE accounts ADD COLUMN deleted_at DATETIME`); err != nil {
		t.Fatal(err)
	}
	if err := changeEmail(t, db, store, u.GetID(), "live@test.com", (*sql.Tx).Rollback); err != nil {
		t.Errorf("a live account beside a deleted_at column: %v", err)
	}
	if _, err := db.Exec(`UPDATE accounts SET deleted_at = '2026-01-02' WHERE id = $1`, u.GetID()); err != nil {
		t.Fatal(err)
	}
	if err := changeEmail(t, db, store, u.GetID(), "new@test.com", (*sql.Tx).Commit); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("a soft-deleted account: %v, want ErrUserNotFound", err)
	}
}

// An id no database can hold is refused before any SQL, so the account a lax driver would match stays as it is.
func TestTxAccountWritesRefuseUnstorableIDs(t *testing.T) {
	db, store, _, _, _ := deleteUserRig(t)
	for i, id := range []string{"a\x00b", "a\xffb"} {
		email := fmt.Sprintf("odd%d@test.com", i)
		if _, err := db.Exec(`INSERT INTO accounts (id, email, password_hash, roles) VALUES ($1, $2, '', '[]')`, id, email); err != nil {
			t.Fatal(err)
		}
		if err := changeEmail(t, db, store, id, "moved@test.com", (*sql.Tx).Commit); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("change the address of %q: %v, want ErrUserNotFound", id, err)
		}
		if err := deleteUser(t, db, store, id, (*sql.Tx).Commit); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("delete %q: %v, want ErrUserNotFound", id, err)
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM accounts WHERE email = $1`, email).Scan(&n); err != nil || n != 1 {
			t.Errorf("the row of %q was written: %d, %v", id, n, err)
		}
	}
}
