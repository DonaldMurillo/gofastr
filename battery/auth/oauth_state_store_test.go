package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestOAuthStateExpiryDuringSQLWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		store := &SQLOAuthStateStore{db: db, table: "replays"}
		mock.ExpectExec("INSERT INTO").WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectExec("DELETE FROM").WillReturnResult(sqlmock.NewResult(0, 0))
		if ok, err := store.Consume(t.Context(), "delayed", time.Now().Add(time.Second)); ok || err != nil {
			t.Fatalf("SQL write completed at expiry: %v, %v", ok, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

type delayedOAuthStates struct{}

func (delayedOAuthStates) Used(context.Context, string) (bool, error) {
	time.Sleep(time.Second)
	return false, nil
}

func (delayedOAuthStates) Consume(_ context.Context, _ string, expiry time.Time) (bool, error) {
	time.Sleep(time.Until(expiry))
	return true, nil
}

func TestOAuthStateExpiryDuringCustomConsume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: delayedOAuthStates{}})
		state, err := p.generateState("mock", "")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(stateTTL - time.Second)
		if _, ok := p.validateAndConsumeState(state, "mock"); ok {
			t.Fatal("accepted state after the custom store finished at expiry")
		}
		if _, _, _, ok := p.verifyState(state, "mock"); ok {
			t.Fatal("a state at its signed expiry can still reach the replay store")
		}
	})
}

func TestOAuthStateExpiryDuringLinkLookup(t *testing.T) {
	p, routes, _, _ := linkFixture(t, &OAuth2UserInfo{Provider: "stub"})
	p.stateStore = delayedOAuthStates{}
	synctest.Test(t, func(t *testing.T) {
		state, err := p.generateState("stub", "user")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(stateTTL - time.Second)
		req := oauthCallbackReq("/auth/oauth/stub/callback?code=c&state="+state, state)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		start := time.Now()
		routes.ServeHTTP(w, req)
		if time.Since(start) != time.Second {
			t.Fatal("callback did not reach the delayed link lookup")
		}
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), reasonInvalidOrExpiredState.Code()) {
			t.Fatalf("state expired during link lookup: %d %s", w.Code, w.Body.String())
		}
	})
}

func TestOAuthReplayShapeBeforeInit(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(AuthConfig{JWTSecret: "test-secret", UserStore: NewEntityUserStore(db, "users")})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"}))
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("automatic SQL replay reported as memory before Init: %+v", got)
	}
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2}))
	if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "2FA enrollments") {
		t.Fatalf("automatic SQL replay hid a sibling memory store: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthSeparateSQLiteReplayShape(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "replay.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	m := New(AuthConfig{JWTSecret: "test-secret", UserStore: NewEntityUserStore(sqltest.OpenMemory(t), "users")})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store}))
	for _, shape := range []framework.DeployShape{{Replicas: 2}, {Disk: framework.DiskEphemeral}} {
		got := storeFindings(m.CheckDeployShape(shape))
		if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "SQLite") {
			t.Errorf("separate SQLite replay store on %+v: %+v", shape, got)
		}
	}
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("persistent SQLite on one replica: %+v", got)
	}
}

func TestOAuthStateReplaySurvivesDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.sqlite")
	open := func() (*sql.DB, *SQLOAuthStateStore) {
		t.Helper()
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		s, err := NewSQLOAuthStateStore(db)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	db, first := open()
	if ok, err := first.Consume(context.Background(), "state-nonce", time.Now().Add(stateTTL)); !ok || err != nil {
		t.Fatalf("first consume = %v, %v", ok, err)
	}
	var stored string
	if err := db.QueryRow("SELECT nonce_hash FROM oauth_state_replays").Scan(&stored); err != nil || stored == "state-nonce" {
		t.Fatalf("stored digest = %q, %v", stored, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, restarted := open()
	if ok, err := restarted.Consume(context.Background(), "state-nonce", time.Now().Add(stateTTL)); ok || err != nil {
		t.Fatalf("replay after reopen = %v, %v", ok, err)
	}
	if used, err := restarted.Used(context.Background(), "state-nonce"); !used || err != nil {
		t.Fatalf("reopened replay record = %v, %v", used, err)
	}
}

func TestOAuthStateConsumedOnceAcrossReplicas(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	first := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01", StateStore: store})
	second := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01", StateStore: store})
	state, err := first.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := []*OAuth2Plugin{first, second}[i%2]
			if _, ok := p.validateAndConsumeState(state, "mock"); ok {
				accepted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := accepted.Load(); got != 1 {
		t.Fatalf("replicas accepted state %d times", got)
	}
}

func TestOAuthStateStoreFailsClosedAtCallback(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	p, _ := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	p.stateStore = unavailableOAuthStates{}
	state, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	mountOAuth2Routes(mgr).ServeHTTP(w, oauthCallbackReq("/auth/oauth/mock/callback?code=c&state="+state, state))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), reasonInvalidOrExpiredState.Code()) {
		t.Fatalf("unavailable replay store callback = %d: %s", w.Code, w.Body.String())
	}
	if p.stateUnspent("nonce") {
		t.Fatal("unavailable replay store allowed a link-flow hop")
	}
}

type unavailableOAuthStates struct{}

func (unavailableOAuthStates) Consume(context.Context, string, time.Time) (bool, error) {
	return false, errors.New("replay store unavailable")
}
func (unavailableOAuthStates) Used(context.Context, string) (bool, error) {
	return false, errors.New("replay store unavailable")
}

type linkLookupFailure struct {
	OAuth2Provider
	lookups, consumes, exchanges int
}

func (f *linkLookupFailure) Used(context.Context, string) (bool, error) {
	f.lookups++
	return false, errors.New("lookup unavailable")
}

func (f *linkLookupFailure) Consume(context.Context, string, time.Time) (bool, error) {
	f.consumes++
	return true, nil
}

func (f *linkLookupFailure) ExchangeCode(context.Context, string) (*OAuth2Token, error) {
	f.exchanges++
	return nil, errors.New("unexpected code exchange")
}

func TestOAuthLinkLookupFailureStopsCallback(t *testing.T) {
	p, routes, _, _ := linkFixture(t, &OAuth2UserInfo{Provider: "stub"})
	f := &linkLookupFailure{OAuth2Provider: p.providers["stub"]}
	p.stateStore, p.providers["stub"] = f, f
	state, err := p.generateState("stub", "user")
	if err != nil {
		t.Fatal(err)
	}
	req := oauthCallbackReq("/auth/oauth/stub/callback?code=c&state="+state, state)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, req)
	if f.lookups != 1 || f.consumes != 0 || f.exchanges != 0 {
		t.Fatalf("lookup failure: lookups=%d consumes=%d exchanges=%d", f.lookups, f.consumes, f.exchanges)
	}
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), reasonInvalidOrExpiredState.Code()) {
		t.Fatalf("lookup failure: %d %s", w.Code, w.Body.String())
	}
}

func TestOAuthMemoryReplayStoreFailsClosedAtCapacity(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	state, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("first state was refused")
	}
	for i := 0; len(p.usedNonces) < nonceMaxEntries; i++ {
		p.usedNonces[time.Unix(int64(i), 0).String()] = time.Now().Add(stateTTL)
	}
	fresh, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.validateAndConsumeState(fresh, "mock"); ok {
		t.Fatal("memory fallback admitted a state after reaching its hard cap")
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); ok {
		t.Fatal("memory capacity pressure forgot a consumed state")
	}
}

func TestOAuthEntityUserStoreSuppliesDurableState(t *testing.T) {
	db := sqltest.OpenMemory(t)
	users := NewEntityUserStore(db, "users")
	mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: users, AllowInMemoryStores: true})
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	mgr.Use(p)
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.stateStore.(*SQLOAuthStateStore); !ok {
		t.Fatalf("automatic replay backend = %T", p.stateStore)
	}
	if stores := p.memoryStores(); len(stores) != 0 {
		t.Fatalf("SQL replay protection described as in-memory: %v", stores)
	}
	got := p.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true, Disk: framework.DiskEphemeral})
	if len(got) != 2 || !got[0].Refuse || got[1].Refuse {
		t.Fatalf("automatic in-memory SQLite: want a replica refusal and scale-to-zero warning: %+v", got)
	}
}

func TestOAuthStateStoreValidationAndFailures(t *testing.T) {
	db := sqltest.OpenMemory(t)
	for _, name := range []string{"bad-name", strings.Repeat("x", query.MaxIdentBytes+1)} {
		if _, err := NewSQLOAuthStateStore(db, name); err == nil {
			t.Fatalf("invalid table %q accepted", name)
		}
	}
	if _, err := NewSQLOAuthStateStore(nil); err == nil {
		t.Fatal("nil replay database accepted")
	}
	if _, err := NewSQLOAuthStateStore(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSQLOAuthStateStore(db); err == nil {
		t.Fatal("unavailable database accepted by constructor")
	}
}

func TestOAuthStateStoreRefusesExpiredAndUnavailable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, err := store.Consume(ctx, "expired", time.Now().Add(-time.Second)); ok || err != nil {
		t.Fatalf("expired nonce accepted: %v, %v", ok, err)
	}
	if ok, err := store.Consume(ctx, "", time.Now().Add(stateTTL)); ok || err != nil {
		t.Fatalf("empty nonce accepted: %v, %v", ok, err)
	}
	if used, err := store.Used(ctx, "unknown"); used || err != nil {
		t.Fatalf("unknown nonce = %v, %v", used, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Consume(ctx, "live", time.Now().Add(stateTTL)); ok || err == nil {
		t.Fatalf("unavailable database accepted a nonce: %v, %v", ok, err)
	}
	if used, err := store.Used(ctx, "live"); used || err == nil {
		t.Fatalf("unavailable database returned a usable lookup: %v, %v", used, err)
	}
}

func TestOAuthStateSweepRetainsLiveReplayRecords(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, err := store.Consume(ctx, "consumed-live", time.Now().Add(stateTTL)); !ok || err != nil {
		t.Fatalf("live state consumption = %v, %v", ok, err)
	}
	if _, err := db.Exec(`INSERT INTO oauth_state_replays VALUES ($1, $2)`, sha256hex("expired"), time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Consume(ctx, "between-sweeps", time.Now().Add(stateTTL)); !ok || err != nil {
		t.Fatalf("state between sweeps = %v, %v", ok, err)
	}
	if used, err := store.Used(ctx, "expired"); !used || err != nil {
		t.Fatalf("cleanup ignored its interval: %v, %v", used, err)
	}
	store.lastSweep = time.Time{}
	if ok, err := store.Consume(ctx, "next-state", time.Now().Add(stateTTL)); !ok || err != nil {
		t.Fatalf("state consumption during sweep = %v, %v", ok, err)
	}
	if used, err := store.Used(ctx, "expired"); used || err != nil {
		t.Fatalf("expired record survived sweep: %v, %v", used, err)
	}
	if ok, err := store.Consume(ctx, "consumed-live", time.Now().Add(stateTTL)); ok || err != nil {
		t.Fatalf("sweep revived a live consumed state: %v, %v", ok, err)
	}
}

func TestOAuthStateStoreQualifiedUserTable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`ATTACH DATABASE $1 AS tenant`, filepath.Join(t.TempDir(), "tenant.sqlite")); err != nil {
		t.Fatal(err)
	}
	users := NewEntityUserStore(db, "tenant.users")
	store, err := users.oauthStateStore()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Consume(context.Background(), "schema-nonce", time.Now().Add(stateTTL)); !ok || err != nil {
		t.Fatalf("qualified replay table consumption = %v, %v", ok, err)
	}
	var records int
	if err := db.QueryRow(`SELECT count(*) FROM tenant.users_oauth_state_replays`).Scan(&records); err != nil || records != 1 {
		t.Fatalf("replay record in users' schema = %d, %v", records, err)
	}
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	if got := p.CheckDeployShape(framework.DeployShape{Disk: framework.DiskEphemeral}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("did not identify the replay file attached to a memory database: %+v", got)
	}
}

func TestOAuthConfiguredReplayStoreTakesPrecedence(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthStateStore(db, "shared_replays")
	if err != nil {
		t.Fatal(err)
	}
	mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: NewEntityUserStore(db, "users"), AllowInMemoryStores: true})
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	mgr.Use(p)
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	state, err := p.generateState("mock", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, accepted := p.validateAndConsumeState(state, "mock"); !accepted {
		t.Fatal("configured replay store refused the first callback")
	}
	nonce, _, _ := strings.Cut(state, ".")
	if used, err := store.Used(context.Background(), nonce); !used || err != nil {
		t.Fatalf("callback did not record its nonce in the configured store: %v, %v", used, err)
	}
}

func TestOAuthMemoryReplayIsReportedOnReplicas(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret", AllowInMemoryStores: true})
	mgr.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"}))
	findings := mgr.CheckDeployShape(framework.DeployShape{Replicas: 2})
	for _, finding := range findings {
		if strings.Contains(finding.Problem, "OAuth state replay nonces") && finding.Refuse {
			return
		}
	}
	t.Fatalf("memory replay protection was not refused on replicas: %+v", findings)
}

func TestOAuthStateSchemaUsesPostgresLock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	mock.ExpectQuery(`SELECT version`).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("PostgreSQL 17"))
	mock.ExpectQuery(`SELECT pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"held"}).AddRow(true))
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS "oauth_state_replays"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT pg_advisory_unlock`).WillReturnRows(sqlmock.NewRows([]string{"released"}).AddRow(true))
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	if got := p.CheckDeployShape(framework.DeployShape{Replicas: 2, Disk: framework.DiskEphemeral}); len(got) != 0 {
		t.Fatalf("shared PostgreSQL refused: %+v", got)
	}
}

func TestOAuthStateExpiryUsesAuthoritativeDBClock(t *testing.T) {
	t.Run("sqlite", testOAuthStateDBClockSQLite)
	t.Run("postgres", testOAuthStateDBClockPostgres)
}

func testOAuthStateDBClockSQLite(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var dbNow int64
	if err := db.QueryRow(`SELECT CAST(strftime('%s', 'now') AS INTEGER)`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	// A nonce at or past the DB clock is swept and cannot be re-inserted even if
	// a slower replica's local clock would still consider it live.
	atBoundary := time.Unix(dbNow, 0)
	if _, err := db.Exec(`INSERT INTO oauth_state_replays (nonce_hash, expires_at) VALUES ($1, $2)`, sha256hex("boundary"), atBoundary.Unix()); err != nil {
		t.Fatal(err)
	}
	store.lastSweep = time.Time{}
	if ok, err := store.Consume(ctx, "trigger-live", time.Unix(dbNow+600, 0)); !ok || err != nil {
		t.Fatalf("live trigger consume = %v, %v", ok, err)
	}
	if used, err := store.Used(ctx, "boundary"); used || err != nil {
		t.Fatalf("boundary record was not swept at DB clock: used=%v err=%v", used, err)
	}
	if ok, err := store.Consume(ctx, "boundary", atBoundary); ok || err != nil {
		t.Fatalf("swept boundary nonce was re-accepted under DB clock: ok=%v err=%v", ok, err)
	}
	if used, err := store.Used(ctx, "boundary"); used || err != nil {
		t.Fatalf("SQL WHERE guard inserted expired boundary nonce: used=%v err=%v", used, err)
	}
}

func testOAuthStateDBClockPostgres(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	mock.ExpectQuery(`SELECT version`).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("PostgreSQL 17"))
	mock.ExpectQuery(`SELECT pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"held"}).AddRow(true))
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS "oauth_state_replays"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT pg_advisory_unlock`).WillReturnRows(sqlmock.NewRows([]string{"released"}).AddRow(true))
	store, err := NewSQLOAuthStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(stateTTL)
	mock.ExpectExec(`INSERT INTO "oauth_state_replays" \(nonce_hash, expires_at\) SELECT \$1, \$2 WHERE \$2 > CAST\(FLOOR\(EXTRACT\(EPOCH FROM clock_timestamp\(\)\)\) AS BIGINT\) ON CONFLICT \(nonce_hash\) DO NOTHING`).
		WithArgs(sha256hex("pg-nonce"), exp.Unix()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM "oauth_state_replays" WHERE expires_at <= CAST\(FLOOR\(EXTRACT\(EPOCH FROM clock_timestamp\(\)\)\) AS BIGINT\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	if ok, err := store.Consume(context.Background(), "pg-nonce", exp); !ok || err != nil {
		t.Fatalf("postgres Consume = %v, %v", ok, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthStatePostgresConcurrentBootstrap(t *testing.T) {
	db := openPGForBattery(t)
	db.SetMaxOpenConns(4)
	stores := make(chan OAuthStateStore, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store, err := NewSQLOAuthStateStore(db)
			if err != nil {
				t.Error(err)
				return
			}
			stores <- store
		}()
	}
	wg.Wait()
	close(stores)
	var accepted atomic.Int32
	for store := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := store.Consume(context.Background(), "shared-postgres-nonce", time.Now().Add(stateTTL))
			if err != nil {
				t.Error(err)
			}
			if ok {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := accepted.Load(); got != 1 {
		t.Fatalf("concurrent PostgreSQL stores accepted the same state %d times", got)
	}
}
