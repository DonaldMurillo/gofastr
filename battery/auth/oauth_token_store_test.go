package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// compile-time interface check.
var _ OAuthTokenStore = (*SQLOAuthTokenStore)(nil)

func newSQLOAuthTokenStore(t *testing.T) *SQLOAuthTokenStore {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{
		EncryptionKey: []byte("test-oauth-token-store-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	}
	return s
}

func TestOAuthTokenStore_SaveGet(t *testing.T) {
	s := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	rec := OAuthTokenRecord{
		UserID:       "u1",
		Provider:     "google",
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		Expiry:       time.Now().Add(time.Hour).Truncate(time.Second),
	}
	if err := s.Save(ctx, rec); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := s.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.AccessToken != "at-1" || got.RefreshToken != "rt-1" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if !got.Expiry.Equal(rec.Expiry) {
		t.Fatalf("expiry mismatch: got %v want %v", got.Expiry, rec.Expiry)
	}
}

func TestOAuthTokenStore_SaveUpserts(t *testing.T) {
	s := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	base := OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "old", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)}
	if err := s.Save(ctx, base); err != nil {
		t.Fatal(err)
	}
	base.AccessToken = "new"
	if err := s.Save(ctx, base); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "new" {
		t.Fatalf("upsert failed: got %q want new", got.AccessToken)
	}
}

func TestOAuthTokenStore_GetNotFound(t *testing.T) {
	s := newSQLOAuthTokenStore(t)
	if _, err := s.Get(context.Background(), "nobody", "google"); err != ErrOAuthTokenNotFound {
		t.Fatalf("Get err = %v, want ErrOAuthTokenNotFound", err)
	}
}

func TestOAuthTokenStore_StoredOpaque(t *testing.T) {
	// Tokens must not be stored as bare plaintext columns: a DB dump should
	// not leak the live access/refresh secrets. The SQL store seals them.
	db := sqltest.OpenMemory(t)
	s, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	}
	ctx := context.Background()
	if err := s.Save(ctx, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "super-secret-access", RefreshToken: "super-secret-refresh", Expiry: time.Now().Add(time.Hour)}); err != nil { // not-a-secret: store round-trip fixture
		t.Fatal(err)
	}
	var rawAccess, rawRefresh string
	row := db.QueryRowContext(ctx, "SELECT access_token, refresh_token FROM oauth_tokens WHERE user_id='u1'")
	if err := row.Scan(&rawAccess, &rawRefresh); err != nil {
		t.Fatal(err)
	}
	if rawAccess == "super-secret-access" || rawRefresh == "super-secret-refresh" {
		t.Fatalf("tokens stored as plaintext: access=%q refresh=%q", rawAccess, rawRefresh)
	}
	// And it still round-trips back to plaintext.
	got, err := s.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "super-secret-access" || got.RefreshToken != "super-secret-refresh" {
		t.Fatalf("encrypted round-trip mismatch: %+v", got)
	}
}

// fakeTokenEndpoint serves a refresh_token grant returning a fresh access token.
func fakeTokenEndpoint(t *testing.T, newAccess string, expiresIn int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") == "" {
			http.Error(w, "expected refresh_token grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": newAccess,
			"expires_in":   expiresIn,
			"token_type":   "Bearer",
		})
	}))
}

func TestRefresh_ExpiredTokenRefreshed(t *testing.T) {
	srv := fakeTokenEndpoint(t, "fresh-access", 3600)
	defer srv.Close()

	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	prov.httpClient = &http.Client{Timeout: 60 * time.Second, Transport: tr}

	store := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	// Stored token is already expired but has a refresh token.
	if err := store.Save(ctx, OAuthTokenRecord{
		UserID:       "u1",
		Provider:     "google",
		AccessToken:  "stale-access", // not-a-secret: refresh-path fixture
		RefreshToken: "rt-valid",     // not-a-secret: refresh-path fixture
		Expiry:       time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	rec, err := RefreshOAuthToken(ctx, store, prov, "u1")
	if err != nil {
		t.Fatalf("RefreshOAuthToken: %v", err)
	}
	if rec.AccessToken != "fresh-access" {
		t.Fatalf("access token not refreshed: got %q", rec.AccessToken)
	}
	// Store updated.
	got, err := store.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "fresh-access" {
		t.Fatalf("store not updated: got %q", got.AccessToken)
	}
	if !got.Expiry.After(time.Now()) {
		t.Fatalf("expiry not advanced: %v", got.Expiry)
	}
}

func TestRefresh_KeepsRefreshTokenWhenOmitted(t *testing.T) {
	// Google does not re-issue the refresh token on a refresh grant; the
	// stored one must be retained.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "expires_in": 3600})
	}))
	defer srv.Close()
	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	store := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	_ = store.Save(ctx, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "old", RefreshToken: "rt-keep", Expiry: time.Now().Add(-time.Minute)})
	rec, err := RefreshOAuthToken(ctx, store, prov, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.RefreshToken != "rt-keep" {
		t.Fatalf("refresh token dropped: got %q want rt-keep", rec.RefreshToken)
	}
}

func TestValidToken_RefreshesNearExpiry(t *testing.T) {
	srv := fakeTokenEndpoint(t, "renewed", 3600)
	defer srv.Close()
	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	store := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	// Expires in 10s, inside the default skew window, so ValidToken refreshes.
	_ = store.Save(ctx, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "almost-dead", RefreshToken: "rt", Expiry: time.Now().Add(10 * time.Second)}) // not-a-secret: expiry fixture
	at, err := ValidOAuthToken(ctx, store, prov, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if at != "renewed" {
		t.Fatalf("ValidOAuthToken did not refresh near expiry: got %q", at)
	}
}

func TestValidToken_NoRefreshWhenFresh(t *testing.T) {
	// Endpoint that fails the test if hit.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("token endpoint should not be called for a fresh token")
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()
	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	store := newSQLOAuthTokenStore(t)
	ctx := context.Background()
	_ = store.Save(ctx, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "fresh", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)})
	at, err := ValidOAuthToken(ctx, store, prov, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if at != "fresh" {
		t.Fatalf("got %q want fresh", at)
	}
}

func TestLogin_PersistsRefreshToken(t *testing.T) {
	mock := &mockProvider{
		name: "mock",
		tokenResp: &OAuth2Token{
			AccessToken:  "access-1",  // not-a-secret: listing fixture
			RefreshToken: "refresh-1", // not-a-secret: listing fixture
			Expiry:       time.Now().Add(time.Hour),
		},
		userResp: &OAuth2UserInfo{ID: "ext-1", Email: "bob@example.com", Name: "Bob", Provider: "mock"},
	}
	userStore := newMemoryUserStore()
	tokStore := newSQLOAuthTokenStore(t)
	mgr := New(AuthConfig{JWTSecret: "test-secret", SessionTTL: 24 * time.Hour, SessionCookie: "session_id", UserStore: userStore, AllowInMemoryStores: true})
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": mock},
		StateSecret: "test-secret-key-state",
		TokenStore:  tokStore,
	})
	mgr.Use(plugin)
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// Pre-seed bob AND pre-link the (provider, id) the mock will return.
	// The callback resolves via the link (a re-login), and the test then
	// verifies the refresh token was persisted for that user. Without the
	// pre-link, the new linking contract refuses the callback (bob has a
	// password; an unverified email match must not bind).
	bob := seedUser(t, userStore, "bob@example.com", "pw-existing")
	if err := userStore.LinkOAuth(context.Background(), bob.GetID(), "mock", "ext-1"); err != nil {
		t.Fatalf("LinkOAuth: %v", err)
	}

	r := mountOAuth2Routes(mgr)
	// Redirect to mint a valid state.
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/auth/oauth/mock", nil))
	state := strings.TrimPrefix(rw.Header().Get("Location"), "https://example.com/auth?state=")

	cbW := httptest.NewRecorder()
	r.ServeHTTP(cbW, oauthCallbackReq("/auth/oauth/mock/callback?code=c&state="+state, state))
	if cbW.Code != http.StatusFound {
		t.Fatalf("callback code = %d: %s", cbW.Code, cbW.Body.String())
	}

	u, _, err := userStore.FindByEmail(context.Background(), "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := tokStore.Get(context.Background(), u.GetID(), "mock")
	if err != nil {
		t.Fatalf("token not persisted at login: %v", err)
	}
	if rec.RefreshToken != "refresh-1" {
		t.Fatalf("refresh token = %q, want refresh-1", rec.RefreshToken)
	}
}

func TestGoogleRefreshToken_ParsesResponse(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.Form
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ga", "expires_in": 1800})
	}))
	defer srv.Close()
	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	tok, err := prov.RefreshToken(context.Background(), "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "ga" {
		t.Fatalf("access = %q", tok.AccessToken)
	}
	if gotForm.Get("grant_type") != "refresh_token" || gotForm.Get("client_id") != "cid" {
		t.Fatalf("unexpected form: %v", gotForm)
	}
}

func TestOAuthStore_RequiresKey(t *testing.T) {
	db := sqltest.OpenMemory(t)
	// Empty EncryptionKey must fail closed, refresh tokens are password-
	// equivalent and must never be sealed with a default key.
	if _, err := NewSQLOAuthTokenStore(db); err == nil {
		t.Fatal("expected error for empty EncryptionKey, got nil")
	}
	if _, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("real-key-material-xyz")}); err != nil {
		t.Fatalf("non-empty key should succeed: %v", err)
	}
}

// Property: read-modify-write on persisted auth state must not blind-write
// over a concurrent mutation (lost update). RefreshOAuthToken does
// Get → provider exchange → Save of the FULL row while SQLOAuthTokenStore.Save
// is an unconditional upsert with no version column, so a newer grant Saved
// during the exchange (the OAuth callback's Save of a brand-new
// authorization after the user re-authenticates) is overwritten with the
// stale row. When the provider omits a refresh token on the refresh grant
// (Google's typical behavior) the OLD refresh token is written back over
// the newer one; under provider rotation the provider has already killed
// the old grant when it issued the new one, so the stored linkage bricks
// until the user re-logs-in.
//
// The interleaving is injected at the exact seam: the token endpoint
// applies the newer Save WHILE the refresh exchange is in flight (after
// RefreshOAuthToken's Get, before its Save).
func TestRefreshDoesNotClobberNewerToken(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{
		EncryptionKey: []byte("test-oauth-token-store-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	}
	ctx := context.Background()

	// The stale grant the refresh path reads first.
	if err := store.Save(ctx, OAuthTokenRecord{
		UserID:       "u1",
		Provider:     "google",
		AccessToken:  "stale-access", // not-a-secret: refresh-race fixture
		RefreshToken: "rt-old",       // not-a-secret: refresh-race fixture
		Expiry:       time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// While the exchange is in flight, the login callback Saves a brand-new
	// grant carrying a rotated refresh token. The endpoint's response omits
	// refresh_token (Google behavior), so the refresh path keeps the OLD
	// one and writes it back.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := store.Save(ctx, OAuthTokenRecord{
			UserID:       "u1",
			Provider:     "google",
			AccessToken:  "newer-access", // not-a-secret: refresh-race fixture
			RefreshToken: "rt-newer",     // not-a-secret: refresh-race fixture
			Expiry:       time.Now().Add(time.Hour),
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "refreshed-access", "expires_in": 3600})
	}))
	defer srv.Close()
	prov := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	prov.tokenEndpoint = srv.URL
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	prov.httpClient = &http.Client{Timeout: 60 * time.Second, Transport: tr}

	if _, err := RefreshOAuthToken(ctx, store, prov, "u1"); err != nil {
		t.Fatalf("RefreshOAuthToken: %v", err)
	}

	got, err := store.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if got.RefreshToken != "rt-newer" {
		t.Fatalf("SECURITY: [oauth-refresh-lost-update] stale refresh token clobbered the newer grant: stored %q, want \"rt-newer\". RefreshOAuthToken's unconditional Save lost the login callback's rotated token; under provider rotation the linkage bricks until re-login", got.RefreshToken)
	}
}

// migrateRefreshSHA must finish scanning and close its rows before running
// UPDATEs; writing inside rows.Next deadlocks a single-connection SQLite pool.
func TestSQLOAuthTokenStore_MigrateRefreshSHASingleConn(t *testing.T) {
	db := sqltest.OpenMemory(t)
	db.SetMaxOpenConns(1)

	key := []byte("test-oauth-migrate-key-0123456789abcdef")
	sealer, err := newAEADSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	at1, _ := sealer.seal("at-1")
	rt1, _ := sealer.seal("rt-1")
	at2, _ := sealer.seal("at-2")
	rt2, _ := sealer.seal("rt-2")

	// Legacy table shape before refresh_sha and refresh_lease_ms existed.
	if _, err := db.Exec(`CREATE TABLE oauth_tokens (
		user_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		access_token TEXT NOT NULL,
		refresh_token TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		PRIMARY KEY (user_id, provider)
	)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][4]string{
		{"u1", "google", at1, rt1},
		{"u2", "github", at2, rt2},
	} {
		if _, err := db.Exec(`INSERT INTO oauth_tokens (user_id, provider, access_token, refresh_token, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			row[0], row[1], row[2], row[3], time.Now().Add(time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}

	done := make(chan *SQLOAuthTokenStore, 1)
	errCh := make(chan error, 1)
	go func() {
		s, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: key})
		if err != nil {
			errCh <- err
			return
		}
		done <- s
	}()

	var store *SQLOAuthTokenStore
	select {
	case err := <-errCh:
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	case store = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("DEADLOCK: migrateRefreshSHA blocked on MaxOpenConns(1) SQLite while writing inside rows.Next")
	}

	ctx := context.Background()
	saved, err := store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-1-new", RefreshToken: "rt-1-new", Expiry: time.Now().Add(time.Hour), // not-a-secret: made-up test values
	}, "rt-1")
	if err != nil || !saved {
		t.Fatalf("SaveIfRefreshUnchanged after migration = (%v, %v), want (true, nil)", saved, err)
	}
}

func newPositionalOAuthTokenStore(t *testing.T) (*SQLOAuthTokenStore, time.Time) {
	t.Helper()
	db := sqltest.OpenPositional(t)
	store, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{
		EncryptionKey: []byte("test-oauth-positional-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	}
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := store.Save(context.Background(), OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-1", RefreshToken: "rt-1", Expiry: exp,
	}); err != nil {
		t.Fatal(err)
	}
	return store, exp
}

// LeaseRefresh must number its $1..$5 placeholders in ascending textual order
// so positional-binding SQLite drivers bind every parameter to the intended column.
func TestSQLOAuthTokenStore_PositionalLeaseRefresh(t *testing.T) {
	store, _ := newPositionalOAuthTokenStore(t)
	ctx := context.Background()

	got, err := store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || !got {
		t.Fatalf("first LeaseRefresh = (%v, %v), want (true, nil)", got, err)
	}
	got, err = store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || got {
		t.Fatalf("competing LeaseRefresh = (%v, %v), want (false, nil)", got, err)
	}
	if err := store.ReleaseRefresh(ctx, "u1", "google", "rt-1"); err != nil {
		t.Fatalf("ReleaseRefresh: %v", err)
	}
	got, err = store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || !got {
		t.Fatalf("LeaseRefresh after release = (%v, %v), want (true, nil)", got, err)
	}
}

// SaveIfRefreshUnchanged must number its $1..$7 placeholders in ascending
// textual order so positional-binding SQLite drivers bind every column cleanly.
func TestSQLOAuthTokenStore_PositionalSaveIfRefreshUnchanged(t *testing.T) {
	store, _ := newPositionalOAuthTokenStore(t)
	ctx := context.Background()

	nextExp := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	saved, err := store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-wrong", RefreshToken: "rt-wrong", Expiry: nextExp, // not-a-secret: made-up test values
	}, "rt-stale")
	if err != nil || saved {
		t.Fatalf("stale SaveIfRefreshUnchanged = (%v, %v), want (false, nil)", saved, err)
	}
	saved, err = store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-2", RefreshToken: "rt-2", Expiry: nextExp,
	}, "rt-1")
	if err != nil || !saved {
		t.Fatalf("matching SaveIfRefreshUnchanged = (%v, %v), want (true, nil)", saved, err)
	}
	rec, err := store.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "at-2" || rec.RefreshToken != "rt-2" || !rec.Expiry.Equal(nextExp) {
		t.Fatalf("stored record after CAS = %+v, want at-2/rt-2/%v", rec, nextExp)
	}
}
