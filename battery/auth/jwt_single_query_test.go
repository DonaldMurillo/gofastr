package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type countingConnector struct {
	drv     driver.Driver
	dsn     string
	queries *atomic.Int64
}

func (c countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return countingConn{Conn: conn, queries: c.queries}, nil
}

func (c countingConnector) Driver() driver.Driver { return c.drv }

type countingConn struct {
	driver.Conn
	queries *atomic.Int64
}

func (c countingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.queries.Add(1)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c countingConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.Conn.Begin()
}

func openCountingSQLite(t *testing.T) (*sql.DB, *atomic.Int64) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "auth.db")
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	drv := raw.Driver()
	_ = raw.Close()
	var count atomic.Int64
	db := sql.OpenDB(countingConnector{drv: drv, dsn: dsn, queries: &count})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db, &count
}

type wrappedEntityUsers struct {
	*EntityUserStore
	findByIDCalls int
}

func (w *wrappedEntityUsers) FindByID(ctx context.Context, id string) (User, error) {
	w.findByIDCalls++
	return w.EntityUserStore.FindByID(ctx, id)
}

func TestJWTEntityUserStoreSingleQuery(t *testing.T) {
	db, count := openCountingSQLite(t)
	store := NewEntityUserStore(db, "auth_users")
	store.reprobeEvery = time.Hour
	if err := store.EnsureSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	hash, err := HashPassword("supersecret1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(t.Context(), "alice@example.com", hash, []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	j := NewJWTAuth("test-secret-key-0123456789abcdef", time.Hour)
	j.SetUserStore(store)

	// Warm up liveRows deleted_at probe so steady-state request counts are exact.
	if _, err := store.FindByID(t.Context(), u.GetID()); err != nil {
		t.Fatal(err)
	}

	tok := mintCountingToken(t, j, u, count)
	assertJWTConsumesQueries(t, j, tok, count, http.StatusOK, 1, "alice@example.com")
	assertUntaggedTokenSkipsDB(t, j, u, count)
	assertJWTSurvivesEmailChangeInOneQuery(t, db, store, j, u, tok, count)
	assertJWTRevokesOnPasswordChangeInOneQuery(t, store, j, u, tok, count)
	assertWrappedEntityStoreNotBypassed(t, store, j.Secret, u.GetID(), "alice-new@example.com")
}

func mintCountingToken(t *testing.T, j *JWTAuth, u User, count *atomic.Int64) string {
	t.Helper()
	count.Store(0)
	tok, err := j.GenerateToken(u)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("GenerateToken ran %d queries, want 1", got)
	}
	return tok
}

func assertJWTConsumesQueries(t *testing.T, j *JWTAuth, tok string, count *atomic.Int64, wantStatus int, wantQueries int64, wantEmail string) {
	t.Helper()
	var gotUser User
	h := RequireAuth(j)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := handler.GetUser(r.Context())
		gotUser, _ = raw.(User)
		w.WriteHeader(http.StatusOK)
	}))
	count.Store(0)
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d", rec.Code, wantStatus)
	}
	if got := count.Load(); got != wantQueries {
		t.Fatalf("RequireAuth against *EntityUserStore ran %d SQL queries, want %d", got, wantQueries)
	}
	if wantEmail != "" && (gotUser == nil || gotUser.GetEmail() != wantEmail) {
		t.Fatalf("resolved user = %#v, want email %q", gotUser, wantEmail)
	}
}

func assertUntaggedTokenSkipsDB(t *testing.T, j *JWTAuth, u User, count *atomic.Int64) {
	t.Helper()
	bareTok, err := NewJWTAuth(j.Secret, time.Hour).GenerateToken(u)
	if err != nil {
		t.Fatal(err)
	}
	assertJWTConsumesQueries(t, j, bareTok, count, http.StatusUnauthorized, 0, "")
}

func assertJWTSurvivesEmailChangeInOneQuery(t *testing.T, db *sql.DB, store *EntityUserStore, j *JWTAuth, u User, tok string, count *atomic.Int64) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ChangeEmailTx(t.Context(), tx, u.GetID(), "alice-new@example.com"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertJWTConsumesQueries(t, j, tok, count, http.StatusOK, 1, "alice-new@example.com")
}

func assertJWTRevokesOnPasswordChangeInOneQuery(t *testing.T, store *EntityUserStore, j *JWTAuth, u User, tok string, count *atomic.Int64) {
	t.Helper()
	newHash, err := HashPassword("brandnewsecret2")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPassword(t.Context(), u.GetID(), newHash); err != nil {
		t.Fatal(err)
	}
	assertJWTConsumesQueries(t, j, tok, count, http.StatusUnauthorized, 1, "")
}

func assertWrappedEntityStoreNotBypassed(t *testing.T, store *EntityUserStore, secret, userID, email string) {
	t.Helper()
	wrapped := &wrappedEntityUsers{EntityUserStore: store}
	jw := NewJWTAuth(secret, time.Hour)
	jw.SetUserStore(wrapped)
	tok, err := jw.GenerateToken(&BasicUser{ID: userID, Email: email})
	if err != nil {
		t.Fatalf("GenerateToken via wrapper: %v", err)
	}
	c, err := jw.ValidateToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := jw.resolveOwner(t.Context(), c); !ok {
		t.Fatal("resolveOwner via wrapper failed")
	}
	if wrapped.findByIDCalls == 0 {
		t.Fatal("wrapper FindByID override was bypassed by *EntityUserStore fast path")
	}
}
