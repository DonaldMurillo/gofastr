package embed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func newSQLiteBurnStore(t *testing.T) *SQLBurnStore {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/burn.db?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := NewSQLBurnStore(db)
	if err != nil {
		t.Fatalf("NewSQLBurnStore: %v", err)
	}
	return s
}

func eachBurnStore(t *testing.T, fn func(t *testing.T, s BurnStore)) {
	for _, c := range []struct {
		name string
		mk   func(*testing.T) BurnStore
	}{
		{"memory", func(*testing.T) BurnStore { return NewMemoryBurnStore() }},
		{"sqlite", func(t *testing.T) BurnStore { return newSQLiteBurnStore(t) }},
	} {
		t.Run(c.name, func(t *testing.T) { fn(t, c.mk(t)) })
	}
}

func mustBurn(t *testing.T, s BurnStore, id, grant string, exp time.Time) (string, bool) {
	t.Helper()
	got, replay, err := s.Burn(context.Background(), id, grant, exp)
	if err != nil {
		t.Fatalf("Burn(%q): %v", id, err)
	}
	return got, replay
}

func assertBurnStorePrunes(t *testing.T, s interface {
	BurnStore
	Prune(context.Context, time.Time) error
}) {
	t.Helper()
	now := time.Now()
	mustBurn(t, s, "live", "g1", now.Add(time.Hour))
	mustBurn(t, s, "dead", "g2", now.Add(-time.Hour))
	if err := s.Prune(context.Background(), now); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, replay := mustBurn(t, s, "live", "g3", now.Add(time.Hour)); !replay {
		t.Error("Prune removed a live burn")
	}
	if _, replay := mustBurn(t, s, "dead", "g4", now.Add(time.Hour)); replay {
		t.Error("Prune left an expired burn behind")
	}
}

func testBurnStoreContention(t *testing.T, s BurnStore) {
	t.Helper()
	const racers = 32
	wins := make([]bool, racers)
	grants := make([]string, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got, replay, err := s.Burn(context.Background(), "contended", fmt.Sprintf("grant-%d", i), time.Now().Add(time.Hour))
			if err != nil {
				t.Errorf("racer %d: %v", i, err)
				return
			}
			wins[i], grants[i] = !replay, got
		}(i)
	}
	close(start)
	wg.Wait()
	winners := 0
	distinct := map[string]struct{}{}
	for i := range racers {
		if wins[i] {
			winners++
		}
		distinct[grants[i]] = struct{}{}
	}
	if winners != 1 || len(distinct) != 1 {
		t.Fatalf("%d racers: winners=%d distinctGrants=%d, want 1 and 1", racers, winners, len(distinct))
	}
}

func burnStoreContract(t *testing.T, name string, mk func(t *testing.T) BurnStore) {
	t.Run(name+"/first caller wins", func(t *testing.T) {
		if got, replay := mustBurn(t, mk(t), "n1", "grant-1", time.Now().Add(time.Hour)); replay || got != "grant-1" {
			t.Fatalf("first burn: got=%q replay=%v", got, replay)
		}
	})
	t.Run(name+"/replay returns the original grant", func(t *testing.T) {
		s := mk(t)
		mustBurn(t, s, "n1", "grant-1", time.Now().Add(time.Hour))
		if got, replay := mustBurn(t, s, "n1", "grant-2", time.Now().Add(time.Hour)); !replay || got != "grant-1" {
			t.Errorf("replay: got=%q replay=%v, want grant-1 and replay=true", got, replay)
		}
	})
	t.Run(name+"/spent past the window", func(t *testing.T) {
		s := mk(t)
		mustBurn(t, s, "n1", "grant-1", time.Now().Add(-time.Second))
		if got, replay := mustBurn(t, s, "n1", "grant-2", time.Now().Add(time.Hour)); !replay || got != "" {
			t.Errorf("expired burn: got=%q replay=%v, want empty replay", got, replay)
		}
	})
	t.Run(name+"/distinct nonces are independent", func(t *testing.T) {
		s := mk(t)
		for i := range 5 {
			id := fmt.Sprintf("n%d", i)
			if got, replay := mustBurn(t, s, id, "grant-"+id, time.Now().Add(time.Hour)); replay || got != "grant-"+id {
				t.Fatalf("%s: got=%q replay=%v", id, got, replay)
			}
		}
	})
	t.Run(name+"/one winner under contention", func(t *testing.T) {
		testBurnStoreContention(t, mk(t))
	})
}

func TestMemoryBurnStoreContract(t *testing.T) {
	burnStoreContract(t, "memory", func(t *testing.T) BurnStore { return NewMemoryBurnStore() })
}

func TestSQLBurnStoreContract(t *testing.T) {
	burnStoreContract(t, "sqlite", func(t *testing.T) BurnStore { return newSQLiteBurnStore(t) })
}

func TestSQLBurnStorePrunes(t *testing.T) {
	assertBurnStorePrunes(t, newSQLiteBurnStore(t))
}

func TestSQLBurnStoreRejectsBadTable(t *testing.T) {
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/burn.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := NewSQLBurnStore(db, WithBurnTable("bad name; DROP TABLE users")); err == nil {
		t.Error("unsafe table identifier was accepted")
	}
	if _, err := NewSQLBurnStore(nil); err == nil {
		t.Error("nil database was accepted")
	}
}

func TestExchangeAgainstSQLBurnStore(t *testing.T) {
	h := testHost(t, func(c *Config) { c.BurnStore = newSQLiteBurnStore(t) })
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")
	second := mustExchange(t, h, tok, "https://acme.com")
	if !second.Replay || second.Grant != first.Grant {
		t.Fatalf("durable store not idempotent: %+v vs %+v", second, first)
	}
}

func TestStalledClaimGetsNoGrantButStillBurns(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		s := NewMemoryBurnStore()
		if got, replay := mustBurn(t, s, "n1", "grant-late", time.Now().Add(-time.Second)); got != "" || !replay {
			t.Fatalf("late claim minted %q (replay=%v), want spent", got, replay)
		}
		if got, _ := mustBurn(t, s, "n1", "grant-next", time.Now().Add(time.Hour)); got != "" {
			t.Errorf("nonce left unburnt: later caller minted %q", got)
		}
	})
}

func TestNewSQLBurnStore_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := NewSQLBurnStore(db)
		return err
	})
}

func TestMemoryBurnStoreDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryBurnStore(), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Refuse}},
	})
}

func TestHostAsksItsBurnStore(t *testing.T) {
	if got := testHost(t).CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("host on memory burn store, 2 replicas: %+v", got)
	}
}

func TestMemoryBurnStoreSelfPrunesExpiredRows(t *testing.T) {
	now := time.Now()
	s := NewMemoryBurnStore(WithBurnPrunePolicy(2, 0))
	mustBurn(t, s, "dead", "g-dead", now.Add(-time.Hour))
	mustBurn(t, s, "trigger", "g-trigger", now.Add(time.Hour))
	if _, replay := mustBurn(t, s, "dead", "g2", now.Add(time.Hour)); replay {
		t.Fatal("expired burn row survived opportunistic prune")
	}
}

func TestMemoryBurnStoreSelfPruneKeepsLiveRows(t *testing.T) {
	now := time.Now()
	s := NewMemoryBurnStore(WithBurnPrunePolicy(2, 0))
	mustBurn(t, s, "live", "g-live", now.Add(time.Hour))
	mustBurn(t, s, "trigger", "g-trigger", now.Add(time.Hour))
	if _, replay := mustBurn(t, s, "live", "g2", now.Add(time.Hour)); !replay {
		t.Fatal("opportunistic prune removed a still-live burn")
	}
}

func TestMemoryBurnStorePruneRespectsIntervalGate(t *testing.T) {
	now := time.Now()
	s := NewMemoryBurnStore(WithBurnPrunePolicy(1, time.Hour))
	mustBurn(t, s, "a", "ga", now.Add(time.Hour))
	mustBurn(t, s, "dead", "gd", now.Add(-time.Hour))
	if _, replay := mustBurn(t, s, "dead", "g2", now.Add(time.Hour)); !replay {
		t.Fatal("prune ran inside its interval gate")
	}
}

type clockJumpStore struct {
	BurnStore
	jump func()
}

func (s *clockJumpStore) Burn(ctx context.Context, id, grant string, expires time.Time) (string, bool, error) {
	s.jump()
	return s.BurnStore.Burn(ctx, id, grant, expires)
}

func TestFreshNonceExpiringDuringBurnIsExpired(t *testing.T) {
	eachBurnStore(t, func(t *testing.T, base BurnStore) {
		past := time.Now().Add(-time.Hour)
		clock := past
		h := testHost(t, func(c *Config) { c.BurnStore = &clockJumpStore{BurnStore: base, jump: func() { clock = time.Now() }} })
		h.now = func() time.Time { return clock }
		tok, err := MintNonce(h.nonceKey, "dashboard", "u-1", "https://acme.com", nil, time.Minute, past)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); !errors.Is(err, ErrExpired) || res.Grant != "" {
			t.Fatalf("Exchange = %+v, %v; want ErrExpired", res, err)
		}
	})
}

func TestSQLBurnStoreCaseKeptTableRefusedPG(t *testing.T) {
	db := pgtest.DB(t)
	if _, err := db.Exec(`CREATE TABLE "Burns" (nonce_id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("create older table: %v", err)
	}
	_, err := NewSQLBurnStore(db, WithBurnTable("Burns"))
	if err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Burns" RENAME TO "burns"`) {
		t.Fatalf("NewSQLBurnStore over \"Burns\": err = %v, want rename advice", err)
	}
}

func TestSQLBurnStorePruneKeepsRowsInsideTheGraceWindow(t *testing.T) {
	s := newSQLiteBurnStore(t)
	now := time.Now()
	mustBurn(t, s, "within-grace", "g1", now.Add(-time.Minute))
	mustBurn(t, s, "past-grace", "g2", now.Add(-6*time.Minute))
	if err := s.Prune(context.Background(), now); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, replay := mustBurn(t, s, "within-grace", "g3", now.Add(time.Hour)); !replay {
		t.Fatal("Prune deleted a row inside the grace window")
	}
	if _, replay := mustBurn(t, s, "past-grace", "g4", now.Add(time.Hour)); replay {
		t.Fatal("Prune left a row behind past the grace window")
	}
}

func waitNonceExpired(t *testing.T, h *Host, tok string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := h.verifyNonce(tok, time.Now())
		if errors.Is(err, ErrExpired) {
			return
		}
		if err != nil {
			t.Fatalf("verifyNonce: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the nonce never expired")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func expiringHosts(t *testing.T, mutate func(*Config), fn func(t *testing.T, h *Host)) {
	eachBurnStore(t, func(t *testing.T, base BurnStore) {
		synctest.Test(t, func(t *testing.T) {
			fn(t, testHost(t, func(c *Config) {
				c.NonceTTL = time.Second
				c.BurnStore = base
				if mutate != nil {
					mutate(c)
				}
			}))
		})
	})
}

func TestExpiredNonceReturnsLiveGrant(t *testing.T) {
	expiringHosts(t, nil, func(t *testing.T, h *Host) {
		tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
		first := mustExchange(t, h, tok, "https://acme.com")
		waitNonceExpired(t, h, tok)
		again := mustExchange(t, h, tok, "https://acme.com")
		if again.Grant != first.Grant || !again.Replay || !again.Expires.Equal(first.Expires) {
			t.Errorf("reload exchange = %+v, want replay of %+v", again, first)
		}
	})
}

func TestExpiredUnusedNonceMintsNothing(t *testing.T) {
	expiringHosts(t, nil, func(t *testing.T, h *Host) {
		tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
		waitNonceExpired(t, h, tok)
		for i := range 2 {
			if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); !errors.Is(err, ErrExpired) || res.Grant != "" {
				t.Fatalf("try %d: res=%+v err=%v, want ErrExpired", i, res, err)
			}
		}
	})
}

func TestExpiredNonceKeepsOriginChecks(t *testing.T) {
	expiringHosts(t, nil, func(t *testing.T, h *Host) {
		tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
		mustExchange(t, h, tok, "https://acme.com")
		waitNonceExpired(t, h, tok)
		if res, err := h.Exchange(context.Background(), tok, "https://shop.acme.com"); err == nil || res.Grant != "" {
			t.Errorf("expired nonce exchanged from another origin = %+v", res)
		}
		if res, err := h.Exchange(context.Background(), tok+"x", "https://acme.com"); err == nil || res.Grant != "" {
			t.Errorf("tampered expired nonce exchanged = %+v", res)
		}
	})
}

func TestExpiredNonceAfterGrantExpiry(t *testing.T) {
	expiringHosts(t, func(c *Config) { c.GrantTTL = time.Second }, func(t *testing.T, h *Host) {
		tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
		first := mustExchange(t, h, tok, "https://acme.com")
		waitNonceExpired(t, h, tok)
		time.Sleep(time.Until(first.Expires) + 50*time.Millisecond)
		if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); err == nil || res.Grant != "" {
			t.Errorf("exchange after grant expiry = %+v", res)
		}
	})
}

type deadGrantStore struct {
	BurnStore
	dead string
}

func (s *deadGrantStore) Burn(ctx context.Context, id, grant string, expires time.Time) (string, bool, error) {
	if grant == "" {
		return s.dead, true, nil
	}
	return s.BurnStore.Burn(ctx, id, grant, expires)
}

func TestExpiredNonceRechecksStoredGrant(t *testing.T) {
	store := &deadGrantStore{BurnStore: NewMemoryBurnStore()}
	h := testHost(t, func(c *Config) { c.NonceTTL = time.Second; c.BurnStore = store })
	past := time.Now().Add(-2 * time.Hour)
	dead, err := MintGrant(h.grantKey, Nonce{Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com"}, time.Minute, past.Add(time.Hour), past)
	if err != nil {
		t.Fatal(err)
	}
	store.dead = dead
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	waitNonceExpired(t, h, tok)
	if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); !errors.Is(err, ErrExpired) || res.Grant != "" {
		t.Fatalf("Exchange with dead stored grant = %+v, %v; want ErrExpired", res, err)
	}
}

var (
	testNonceKey = []byte("nonce-key-nonce-key-nonce-key-32")
	testGrantKey = []byte("grant-key-grant-key-grant-key-32")
)

type testScreen struct{ path string }

func (s testScreen) RoutePath() string { return s.path }

func newSurfaceErr(s Surface) error {
	_, err := New(Config{Surfaces: []Surface{s}, BurnStore: NewMemoryBurnStore()})
	return err
}

func newSurfaceHost(t *testing.T, s Surface, mutate ...func(*Config)) *Host {
	t.Helper()
	cfg := Config{Surfaces: []Surface{s}, BurnStore: NewMemoryBurnStore()}
	for _, m := range mutate {
		m(&cfg)
	}
	h, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.SetKeys(testNonceKey, testGrantKey)
	return h
}

func testHost(t *testing.T, mutate ...func(*Config)) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name:    "dashboard",
		Screen:  testScreen{"/embed/dashboard"},
		Origins: []string{"https://acme.com", "https://shop.acme.com"},
		Scopes:  []string{"read", "comment"},
		Reach:   []string{"/api/posts"},
	}, mutate...)
}

func middlewareHost(t *testing.T, mutate ...func(*Config)) *Host {
	t.Helper()
	return testHost(t, append([]func(*Config){func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) { return subject, nil }
	}}, mutate...)...)
}

func mustMintNonce(t *testing.T, h *Host, surface, subject, origin string, scopes []string) string {
	t.Helper()
	tok, err := h.MintNonce(context.Background(), surface, subject, origin, scopes)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	return tok
}

func mustExchange(t *testing.T, h *Host, tok, origin string) ExchangeResult {
	t.Helper()
	res, err := h.Exchange(context.Background(), tok, origin)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	return res
}

func grantFor(t *testing.T, h *Host) string {
	t.Helper()
	tok := mustMintNonce(t, h, "dashboard", "u-7", "https://acme.com", nil)
	return mustExchange(t, h, tok, "https://acme.com").Grant
}

type probe struct {
	reached, hasGrant, sawCookie bool
	user                         any
	grant                        Grant
}

func (p *probe) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.reached = true
		p.user, _ = ctxUser(r.Context())
		p.grant, p.hasGrant = GrantFromContext(r.Context())
		p.sawCookie = r.Header.Get("Cookie") != ""
		w.WriteHeader(http.StatusOK)
	})
}

func ctxUser(ctx context.Context) (any, bool) { return handler.GetUser(ctx) }

func serveProbe(wrap func(http.Handler) http.Handler, method, path, grant string, mod func(*http.Request)) (*httptest.ResponseRecorder, *probe) {
	p := &probe{}
	req := httptest.NewRequest(method, path, nil)
	if grant != "" {
		req.Header.Set(GrantHeader, grant)
	}
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	wrap(p.handler()).ServeHTTP(rec, req)
	return rec, p
}

func serveGrant(h *Host, method, path, grant string, mod func(*http.Request)) (*httptest.ResponseRecorder, *probe) {
	return serveProbe(h.Middleware(), method, path, grant, mod)
}

func captureGrantCtx(t *testing.T, h *Host, path, grant string) context.Context {
	t.Helper()
	var held context.Context
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(GrantHeader, grant)
	rec := httptest.NewRecorder()
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held = r.Context()
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || held == nil {
		t.Fatalf("connect %s: status=%d held=%v", path, rec.Code, held != nil)
	}
	return held
}

func TestNewRejectsBadConfig(t *testing.T) {
	ok := Surface{Name: "dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}
	bad := []struct {
		why string
		cfg Config
	}{
		{"no surfaces", Config{BurnStore: NewMemoryBurnStore()}},
		{"no burn store", Config{Surfaces: []Surface{ok}}},
		{"no origins", Config{Surfaces: []Surface{{Name: "dash", Screen: testScreen{"/d"}}}, BurnStore: NewMemoryBurnStore()}},
		{"relative path", Config{Surfaces: []Surface{{Name: "dash", Screen: testScreen{"d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"uppercase name", Config{Surfaces: []Surface{{Name: "Dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"traversal name", Config{Surfaces: []Surface{{Name: "../x", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"duplicate name", Config{Surfaces: []Surface{ok, ok}, BurnStore: NewMemoryBurnStore()}},
	}
	for _, c := range bad {
		if _, err := New(c.cfg); err == nil {
			t.Errorf("New with %s: want an error", c.why)
		}
	}
}

func TestMintNonceEnforcesSurfaceOriginAndScopes(t *testing.T) {
	h := testHost(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, surface, origin string
		scopes                []string
		wantOK                bool
	}{
		{"listed trailing slash", "dashboard", "https://acme.com/", nil, true},
		{"undeclared surface", "nope", "https://acme.com", nil, false},
		{"unlisted origin", "dashboard", "https://evil.com", nil, false},
		{"narrowed scope", "dashboard", "https://acme.com", []string{"read"}, true},
		{"undeclared scope", "dashboard", "https://acme.com", []string{"admin"}, false},
	} {
		if _, err := h.MintNonce(ctx, tc.surface, "u-1", tc.origin, tc.scopes); (err == nil) != tc.wantOK {
			t.Errorf("%s: err=%v wantOK=%v", tc.name, err, tc.wantOK)
		}
	}
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	n, err := VerifyNonce(testNonceKey, tok, time.Now())
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	if len(n.Scopes) != 2 {
		t.Fatalf("scopes = %v, want the surface's declared set", n.Scopes)
	}
}

func TestMintRefusesWithoutKeys(t *testing.T) {
	h, err := New(Config{
		Surfaces:  []Surface{{Name: "dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}},
		BurnStore: NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if h.Ready() {
		t.Fatal("a keyless host reports ready")
	}
	if _, err := h.MintNonce(context.Background(), "dash", "u", "https://acme.com", nil); err == nil {
		t.Error("minting without a key succeeded")
	}
	if _, err := h.Exchange(context.Background(), "emb_x.y", ""); err == nil {
		t.Error("exchanging without a key succeeded")
	}
}

func TestExchangeIsSingleUseAndIdempotent(t *testing.T) {
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")
	if first.Replay {
		t.Fatal("the first exchange reported a replay")
	}
	if !strings.HasPrefix(first.Grant, GrantPrefix) {
		t.Fatalf("grant %q missing prefix", first.Grant)
	}
	second := mustExchange(t, h, tok, "https://acme.com")
	if !second.Replay || second.Grant != first.Grant || !second.Expires.Equal(first.Expires) {
		t.Fatalf("second exchange = %+v, want replay of %+v", second, first)
	}
}

func TestExchangeRejectsSpentNonceAfterWindow(t *testing.T) {
	h := testHost(t, func(c *Config) { c.GrantTTL = 30 * time.Millisecond })
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	mustExchange(t, h, tok, "https://acme.com")
	time.Sleep(60 * time.Millisecond)
	if _, err := h.Exchange(context.Background(), tok, "https://acme.com"); !errors.Is(err, ErrSpent) {
		t.Fatalf("after the idempotency window: err = %v, want ErrSpent", err)
	}
}

func TestExchangeChecksFramedOrigin(t *testing.T) {
	ctx := context.Background()
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	if _, err := h.Exchange(ctx, tok, "https://ACME.com:443/"); err != nil {
		t.Fatalf("normalized-equal framed origin rejected: %v", err)
	}

	h2 := testHost(t)
	tok2 := mustMintNonce(t, h2, "dashboard", "u-1", "https://acme.com", nil)
	for _, bad := range []string{"https://shop.acme.com", "https://evil.com"} {
		if _, err := h2.Exchange(ctx, tok2, bad); err == nil {
			t.Errorf("Exchange(%q) succeeded, want error", bad)
		}
	}
	if res, err := h2.Exchange(ctx, tok2, "https://acme.com"); err != nil || res.Replay {
		t.Errorf("a rejected exchange consumed the nonce: res=%+v err=%v", res, err)
	}
}

func TestExchangeFailsClosedWhenConfigChanges(t *testing.T) {
	ctx := context.Background()
	tok := mustMintNonce(t, testHost(t), "dashboard", "u-1", "https://acme.com", nil)
	gone := newSurfaceHost(t, Surface{Name: "other", Screen: testScreen{"/o"}, Origins: []string{"https://acme.com"}})
	if _, err := gone.Exchange(ctx, tok, "https://acme.com"); err == nil {
		t.Error("a nonce for a removed surface still exchanged")
	}
	delisted := newSurfaceHost(t, Surface{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://other.example"}})
	if _, err := delisted.Exchange(ctx, tok, "https://acme.com"); err == nil {
		t.Error("a nonce for a de-listed origin still exchanged")
	}
}

func TestHostVerifyGrantTracksConfig(t *testing.T) {
	ctx := context.Background()
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", []string{"read"})
	res := mustExchange(t, h, tok, "https://acme.com")
	g, err := h.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	var checked []access.Evaluation
	access.SetObserver(func(e access.Evaluation) { checked = append(checked, e) })
	t.Cleanup(func() { access.SetObserver(nil) })
	if g.Subject != "u-1" || !g.HasScope("read") || g.HasScope("comment") {
		t.Fatalf("grant claims wrong: %+v", g)
	}
	access.SetObserver(nil)
	if len(checked) != 2 || checked[0].Permission != "read" || !checked[0].Granted || checked[0].Path != "scope" || checked[1].Permission != "comment" || checked[1].Granted {
		t.Fatalf("scope checks seen by the coverage observer: %+v", checked)
	}
	if _, err := h.VerifyGrant(ctx, tok); err == nil {
		t.Error("Host.VerifyGrant accepted a nonce")
	}
	delisted := newSurfaceHost(t, Surface{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://other.example"}})
	if _, err := delisted.VerifyGrant(ctx, res.Grant); err == nil {
		t.Error("a grant for a de-listed origin still verified")
	}
}

func TestPrunesExpiredBurns(t *testing.T) {
	assertBurnStorePrunes(t, NewMemoryBurnStore())
}

func TestSpentNonceSurvivesAPruneWhenItOutlivesItsGrant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.BurnStore = NewMemoryBurnStore()
		c.NonceTTL = time.Hour
		c.GrantTTL = 50 * time.Millisecond
		c.GrantMaxAge = time.Hour
	})
	ctx := context.Background()
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")

	time.Sleep(80 * time.Millisecond)
	if err := h.Prune(ctx); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if second, err := h.Exchange(ctx, tok, "https://acme.com"); !errors.Is(err, ErrSpent) {
		t.Fatalf("after prune: res=%+v (first=%q) err=%v, want ErrSpent", second, first.Grant, err)
	}
}

func TestExchangeRequiresAReportedOrigin(t *testing.T) {
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	if _, err := h.Exchange(context.Background(), tok, ""); err == nil {
		t.Fatal("an exchange with no reported origin succeeded")
	}
	if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); err != nil || res.Replay {
		t.Fatalf("the rejected exchange consumed the nonce: res=%+v err=%v", res, err)
	}
}

func TestVerifyGrantIntersectsWithCurrentScopes(t *testing.T) {
	ctx := context.Background()
	wide := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read", "admin"} })
	tok := mustMintNonce(t, wide, "dashboard", "u-1", "https://acme.com", nil)
	res := mustExchange(t, wide, tok, "https://acme.com")
	if g, err := wide.VerifyGrant(ctx, res.Grant); err != nil || !g.HasScope("admin") {
		t.Fatalf("baseline: want admin scope: %+v %v", g, err)
	}

	narrowed := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read"} })
	g, err := narrowed.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant on narrowed host: %v", err)
	}
	if g.HasScope("admin") || !g.HasScope("read") {
		t.Fatalf("narrowed grant scopes = %v, want [read]", g.Scopes)
	}
	ref, err := narrowed.Refresh(ctx, res.Grant)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	after, err := narrowed.VerifyGrant(ctx, ref.Token)
	if err != nil {
		t.Fatalf("VerifyGrant after refresh: %v", err)
	}
	if after.HasScope("admin") {
		t.Fatalf("refresh restored a revoked scope: %v", after.Scopes)
	}
}

func TestMiddlewarePassesThroughOrdinaryRequests(t *testing.T) {
	rec, p := serveGrant(middlewareHost(t), http.MethodGet, "/api/posts", "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "session", Value: "abc"})
	})
	if !p.reached || rec.Code != http.StatusOK || p.hasGrant || !p.sawCookie {
		t.Fatalf("ordinary request: status=%d reached=%v hasGrant=%v sawCookie=%v", rec.Code, p.reached, p.hasGrant, p.sawCookie)
	}
}

func TestMiddlewareAuthenticatesAGrantCarryingRequest(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if got, _ := p.user.(string); got != "u-7" {
		t.Fatalf("handler saw user %v, want u-7", p.user)
	}
	if !p.hasGrant || !p.grant.HasScope("read") {
		t.Fatalf("grant did not reach handler: %+v hasGrant=%v", p.grant, p.hasGrant)
	}
}

type callbackOriginSource struct {
	stubOriginSource
	allows func() bool
}

func (s *callbackOriginSource) Allows(context.Context, string, string) (bool, error) {
	return s.allows(), nil
}

func TestMiddlewareUsesTheSurfaceResolvedDuringVerification(t *testing.T) {
	h := middlewareHost(t)
	now := time.Now()
	token, err := MintGrant(testGrantKey, Nonce{
		Surface: "dashboard", Subject: "u-7", Origin: "https://custom.example",
	}, time.Minute, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	h.originSource = &callbackOriginSource{allows: func() bool {
		delete(h.surfaces, "dashboard")
		return true
	}}
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, token)
	p := &probe{}
	serve := h.Middleware()(p.handler())
	rec := httptest.NewRecorder()
	serve.ServeHTTP(rec, req.Clone(req.Context()))
	if rec.Code != http.StatusOK || !p.hasGrant {
		t.Fatalf("status=%d hasGrant=%t, want 200 with grant", rec.Code, p.hasGrant)
	}
	rec = httptest.NewRecorder()
	serve.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown surface at verification: status=%d, want 401", rec.Code)
	}
}

func TestMiddlewareDiscardsCookiesOnAnEmbedRequest(t *testing.T) {
	h := middlewareHost(t)
	_, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: "someone-elses-session"})
	})
	if p.sawCookie {
		t.Fatal("embed request reached handler with cookie intact")
	}
	if got, _ := p.user.(string); got != "u-7" {
		t.Fatalf("handler saw user %v, want u-7", p.user)
	}
}

func TestMiddlewareRefusesABadGrant(t *testing.T) {
	h := middlewareHost(t)
	nonce := mustMintNonce(t, h, "dashboard", "u-7", "https://acme.com", nil)
	for name, tok := range map[string]string{
		"garbage":        "not-a-grant",
		"a nonce":        nonce,
		"wrong key":      "emg_eyJzIjoiZGFzaGJvYXJkIn0.AAAA",
		"empty-ish junk": "emg_.",
	} {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", tok, nil)
		if rec.Code != http.StatusUnauthorized || p.reached {
			t.Errorf("%s: status=%d reached=%v, want 401 and no handler", name, rec.Code, p.reached)
		}
	}
}

func TestMiddlewareFailsClosedWhenTheSubjectVanishes(t *testing.T) {
	h := middlewareHost(t, func(c *Config) {
		c.Resolve = func(context.Context, string) (any, error) { return nil, context.DeadlineExceeded }
	})
	rec, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), nil)
	if rec.Code != http.StatusForbidden || p.reached {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestCSRFExemptRejectsPathTraversal(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/embed/%2e%2e/%2e%2e/admin/delete", nil)
	if CSRFExempt(req) {
		t.Fatal("CSRFExempt exempted a traversal path that escapes the embed prefix")
	}
}

func TestCSRFExemptSurfacePrefixIsSafeMethodsOnly(t *testing.T) {
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if !CSRFExempt(httptest.NewRequest(m, "/__gofastr/embed/reports", nil)) {
			t.Errorf("%s on surface prefix was not exempt", m)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if CSRFExempt(httptest.NewRequest(m, "/__gofastr/embed/reports/export", nil)) {
			t.Errorf("%s under surface prefix was exempted from CSRF", m)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/embed/reports/export", nil)
	req.Header.Set(GrantHeader, "emg_whatever")
	if !CSRFExempt(req) {
		t.Error("grant-bearing POST lost its exemption")
	}
}

func TestMiddlewareRefusesToRunAfterAnAuthenticator(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, tc := range []struct {
		name string
		seed func(context.Context) context.Context
	}{
		{"a user is already resolved", func(ctx context.Context) context.Context { return handler.SetUser(ctx, "cookie-user") }},
		{"a tenant is already resolved", func(ctx context.Context) context.Context { return handler.SetTenant(ctx, "tenant-of-the-cookie") }},
		{"a tenant id is already resolved", func(ctx context.Context) context.Context { return tenant.SetTenantID(ctx, "tenant-of-the-cookie") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grant, func(r *http.Request) {
				*r = *r.WithContext(tc.seed(r.Context()))
			})
			if p.reached || rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "OUTERMOST") {
				t.Fatalf("status=%d reached=%v body=%q, want 500 naming OUTERMOST", rec.Code, p.reached, rec.Body.String())
			}
		})
	}
}

func TestGrantResponsesAreNotCacheable(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grantFor(t, h), nil)
	if !p.reached {
		t.Fatalf("handler did not run: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if vary := rec.Header().Values("Vary"); !containsFold(vary, GrantHeader) {
		t.Fatalf("Vary = %v, want %q", vary, GrantHeader)
	}
}

type grantReadFromRecorder struct {
	*httptest.ResponseRecorder
	copied bool
}

func (r *grantReadFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.copied = true
	return io.Copy(r.ResponseRecorder, src)
}

func TestGrantCachePolicySurvivesDownstreamHeaders(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, tc := range []struct {
		name   string
		status int
		write  func(http.ResponseWriter)
	}{
		{"explicit", http.StatusAccepted, func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) }},
		{"implicit", http.StatusOK, func(w http.ResponseWriter) { _, _ = w.Write([]byte("asset")) }},
		{"copy", http.StatusOK, func(w http.ResponseWriter) {
			_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader("asset")})
		}},
		{"flush", http.StatusOK, func(w http.ResponseWriter) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
		}},
		{"no write", http.StatusOK, func(http.ResponseWriter) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkGrantCachePolicyCase(t, h, grant, tc.name, tc.status, tc.write)
		})
	}
}

func checkGrantCachePolicyCase(t *testing.T, h *Host, grant, name string, wantStatus int, write func(http.ResponseWriter)) {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Vary", "Accept-Encoding")
		write(w)
	})
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, grant)
	rec := &grantReadFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.Middleware()(next).ServeHTTP(rec, req)
	if name == "copy" && (!rec.copied || rec.Body.String() != "asset") {
		t.Errorf("ReadFrom called=%t body=%q, want true and asset", rec.copied, rec.Body.String())
	}
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != wantStatus {
		t.Errorf("status = %d, want %d", res.StatusCode, wantStatus)
	}
	if got := res.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
	if vary := res.Header.Values("Vary"); !containsFold(vary, GrantHeader) || !containsFold(vary, "Accept-Encoding") {
		t.Errorf("Vary = %v, want %s and Accept-Encoding", vary, GrantHeader)
	}
}

func TestOrdinaryRequestsKeepTheirCacheability(t *testing.T) {
	rec, p := serveGrant(middlewareHost(t), http.MethodGet, "/embed/dashboard", "", nil)
	if !p.reached {
		t.Fatal("request with no grant should pass through untouched")
	}
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("Cache-Control = %q on non-embed request, want empty", got)
	}
}

func TestGrantExpiryBoundsTheRequestContext(t *testing.T) {
	const ttl = 5 * time.Second
	h := middlewareHost(t, func(c *Config) { c.GrantTTL = ttl; c.GrantMaxAge = time.Minute })
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))
	deadline, hadDeadline := held.Deadline()
	if !hadDeadline {
		t.Fatal("request context carried no deadline")
	}
	if until := time.Until(deadline); until > ttl {
		t.Fatalf("deadline is %s away, want bounded by %s", until, ttl)
	}
}

func TestTypedNilSubjectIsNotInstalledAsAUser(t *testing.T) {
	type user struct{ ID string }
	h := testHost(t, func(c *Config) {
		c.Resolve = func(context.Context, string) (any, error) { var u *user; return u, nil }
	})
	_, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grantFor(t, h), nil)
	if !p.reached || p.user != nil {
		t.Fatalf("reached=%v user=%#v, want reached with nil user", p.reached, p.user)
	}
}

func containsFold(vals []string, want string) bool {
	for _, v := range vals {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
}

func TestRequireScopeRefusesAGrantWithoutIt(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodPost, "/embed/dashboard/delete", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestRequireScopeAdmitsADeclaredScope(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("read")(next))
	}, http.MethodGet, "/embed/dashboard/data", grantFor(t, h), nil)
	if !p.reached {
		t.Fatalf("grant carrying read was refused: status %d", rec.Code)
	}
	if p.grant.Subject != "u-7" {
		t.Errorf("subject = %q, want u-7", p.grant.Subject)
	}
}

func TestRequireScopeLetsOrdinaryTrafficPast(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodGet, "/embed/dashboard/data", "", nil)
	if !p.reached {
		t.Fatalf("ordinary request with no grant was refused: status %d", rec.Code)
	}
}

func TestRequireScopeRefusesAnUncheckedGrantHeader(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(h.RequireScope("admin"), http.MethodPost, "/embed/dashboard/delete", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestMiddlewareDropsBearerCredentials(t *testing.T) {
	h := middlewareHost(t)
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard/data", nil)
	req.Header.Set(GrantHeader, grantFor(t, h))
	req.Header.Set("Authorization", "Bearer someone-elses-jwt")
	req.Header.Set("X-API-Key", "gfsk_someone_elses_token")
	req.AddCookie(&http.Cookie{Name: "session", Value: "someone-elses-session"})
	var saw http.Header
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		saw = r.Header.Clone()
	})).ServeHTTP(httptest.NewRecorder(), req)
	for _, hdr := range []string{"Authorization", "X-API-Key", "Cookie"} {
		if saw.Get(hdr) != "" {
			t.Errorf("%s survived into an embed request: %q", hdr, saw.Get(hdr))
		}
	}
}

func TestVerifyRejectsAnEmptyKey(t *testing.T) {
	now := time.Now()
	forgedGrant, err := sign(GrantPrefix, []byte{}, grantClaims{
		Surface: "dashboard", Origin: "https://acme.com",
		Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("sign grant: %v", err)
	}
	if _, err := VerifyGrant(nil, forgedGrant, now); err == nil {
		t.Error("VerifyGrant accepted a token under a nil key")
	}
	forgedNonce, err := sign(NoncePrefix, []byte{}, nonceClaims{
		Surface: "dashboard", ID: "n1", Origin: "https://acme.com",
		Expires: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("sign nonce: %v", err)
	}
	if _, err := VerifyNonce([]byte{}, forgedNonce, now); err == nil {
		t.Error("VerifyNonce accepted a token under an empty key")
	}
}

func TestGrantMaxAgeMustExceedGrantTTL(t *testing.T) {
	_, err := New(Config{
		Surfaces:    []Surface{{Name: "dashboard", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}},
		BurnStore:   NewMemoryBurnStore(),
		GrantTTL:    15 * time.Minute,
		GrantMaxAge: 15 * time.Minute,
	})
	if err == nil {
		t.Fatal("GrantMaxAge == GrantTTL was accepted")
	}
}

type tenantProbe struct {
	reached  bool
	tenantID string
	ctxValue any
}

func serveTenantGrant(t *testing.T, h *Host, mod func(*http.Request)) (*httptest.ResponseRecorder, *tenantProbe) {
	t.Helper()
	p := &tenantProbe{}
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, grantFor(t, h))
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.reached = true
		p.tenantID = tenant.GetTenantID(r.Context())
		p.ctxValue, _ = handler.GetTenant(r.Context())
	})).ServeHTTP(rec, req)
	return rec, p
}

func TestResolveTenantInstallsTheSubjectsTenant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) { return subject, nil }
		c.ResolveTenant = func(_ context.Context, subject string) (string, error) {
			if subject != "u-7" {
				t.Fatalf("resolver saw subject %q, want u-7", subject)
			}
			return "tenant-of-u-7", nil
		}
	})
	_, p := serveTenantGrant(t, h, nil)
	if !p.reached || p.tenantID != "tenant-of-u-7" || p.ctxValue != "tenant-of-u-7" {
		t.Fatalf("tenant probe = %+v, want reached with tenant-of-u-7", p)
	}
}

func TestRequestCannotInfluenceTheResolvedTenant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "correct-tenant", nil }
	})
	_, p := serveTenantGrant(t, h, func(r *http.Request) {
		r.Header.Set("X-Tenant-ID", "attacker-tenant")
		r.Header.Set("X-Tenant", "attacker-tenant")
		r.Header.Set("Cookie", "tenant=attacker-tenant")
	})
	if p.tenantID != "correct-tenant" {
		t.Fatalf("tenant = %q — request influenced it", p.tenantID)
	}
}

func TestResolveTenantErrorFailsClosed(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", errors.New("tenant lookup down") }
	})
	rec, p := serveTenantGrant(t, h, nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestWithoutResolveTenantNothingIsInstalled(t *testing.T) {
	_, p := serveTenantGrant(t, testHost(t), nil)
	if !p.reached || p.tenantID != "" || p.ctxValue != nil {
		t.Fatalf("tenant probe = %+v, want reached with empty tenant", p)
	}
}

func TestEmptyTenantIsNotAnError(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", nil }
	})
	_, p := serveTenantGrant(t, h, nil)
	if !p.reached || p.tenantID != "" {
		t.Fatalf("tenant probe = %+v, want reached with empty tenant", p)
	}
}

func TestRecheckRepeatsTheSubjectLookups(t *testing.T) {
	tid, gone, userless := "tenant-a", false, false
	h := testHost(t, func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) {
			if gone {
				return nil, errors.New("subject deleted")
			}
			if userless {
				return nil, nil
			}
			return subject, nil
		}
		c.ResolveTenant = func(context.Context, string) (string, error) { return tid, nil }
	})
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))

	tid = "tenant-b"
	if fresh, ok := handler.RecheckPrincipal(held); !ok || tenant.GetTenantID(fresh) != "tenant-b" {
		t.Fatalf("re-check = (%q, %v), want tenant-b", tenant.GetTenantID(fresh), ok)
	}
	tid = ""
	if fresh, ok := handler.RecheckPrincipal(held); !ok || tenant.GetTenantID(fresh) != "" {
		t.Fatalf("re-check kept tenant %q", tenant.GetTenantID(fresh))
	}
	userless = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed for userless subject")
	}
	gone = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed for deleted subject")
	}
}

func TestRecheckFailsOnTenantLookupError(t *testing.T) {
	var down bool
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) {
			if down {
				return "", errors.New("tenant lookup down")
			}
			return "tenant-a", nil
		}
	})
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))
	down = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed while tenant lookup failed")
	}
}

func grantStatus(t *testing.T, h *Host, path string) (int, bool) {
	t.Helper()
	rec, p := serveGrant(h, http.MethodGet, path, grantFor(t, h), nil)
	return rec.Code, p.reached
}

func assertMayReach(t *testing.T, s *ResolvedSurface, label string, in, out []string) {
	t.Helper()
	for _, p := range in {
		if !s.MayReach(p) {
			t.Errorf("%s: MayReach(%q) = false, want true", label, p)
		}
	}
	for _, p := range out {
		if s.MayReach(p) {
			t.Errorf("%s: MayReach(%q) = true, want false", label, p)
		}
	}
}

func TestGrantReachesOnlyItsSurfaceAndDeclaredPrefixes(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, ok := range []string{"/embed/dashboard", "/embed/dashboard/rows", "/__gofastr/action", "/__gofastr/lazy.js", "/api/posts", "/api/posts/42"} {
		if rec, _ := serveGrant(h, http.MethodPost, ok, grant, nil); rec.Code == http.StatusForbidden {
			t.Errorf("%s was refused; it is in reach", ok)
		}
	}
	for _, denied := range []string{"/admin/users", "/auth/tokens", "/mcp", "/api/invoices", "/openapi.json", "/embed/dashboard-admin"} {
		if rec, _ := serveGrant(h, http.MethodPost, denied, grant, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s answered %d, want 403", denied, rec.Code)
		}
	}
}

func TestReachMatchesTheCleanedPath(t *testing.T) {
	h := middlewareHost(t)
	if _, p := serveGrant(h, http.MethodPost, "/embed/dashboard/../../admin/users", grantFor(t, h), nil); p.reached {
		t.Fatal("traversal reached an admin route under the surface prefix")
	}
}

func TestReachRefusalNamesTheReachEntry(t *testing.T) {
	h := middlewareHost(t)
	rec, _ := serveGrant(h, http.MethodPost, "/api/invoices/42", grantFor(t, h), nil)
	body := rec.Body.String()
	for _, want := range []string{"dashboard", "/api/invoices/42", `"/api/invoices"`} {
		if !strings.Contains(body, want) {
			t.Errorf("403 body does not mention %s:\n%s", want, body)
		}
	}
}

func TestReachRefusesConfigurationsThatCannotBeRight(t *testing.T) {
	for _, bad := range []struct{ reach, why string }{
		{"/", "the whole app"},
		{"/mcp", "a framework-mounted route"},
		{"/admin", "the back office"},
		{"/auth/tokens", "token minting"},
		{"/admin/reports", "beneath a framework-mounted route"},
		{"relative", "not absolute"},
	} {
		if err := newSurfaceErr(Surface{
			Name: "dashboard", Screen: testScreen{"/embed/dashboard"},
			Origins: []string{"https://acme.com"}, Reach: []string{bad.reach},
		}); err == nil {
			t.Errorf("Reach %q (%s) was accepted at boot", bad.reach, bad.why)
		}
	}
	if err := newSurfaceErr(Surface{
		Name: "dashboard", Screen: testScreen{"/embed/dashboard"},
		Origins: []string{"https://acme.com"}, Reach: []string{"/api/orders"},
	}); err != nil {
		t.Errorf("legitimate Reach was refused: %v", err)
	}
}

func assertRoutedPathRefused(t *testing.T, raw string) {
	t.Helper()
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		t.Fatalf("ParseRequestURI(%q): %v", raw, err)
	}
	if got, ok := RoutedPath(u); ok {
		t.Errorf("RoutedPath(%q) = (%q, true), want refused (URL.Path=%q EscapedPath=%q)", raw, got, u.Path, u.EscapedPath())
	}
}

func assertRoutedPathOK(t *testing.T, raw, want string) {
	t.Helper()
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		t.Fatalf("ParseRequestURI(%q): %v", raw, err)
	}
	if got, ok := RoutedPath(u); !ok || got != want {
		t.Errorf("RoutedPath(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
	}
}

func TestEncodedPathCannotOutrunTheRouter(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"encoded dot segments clean into the surface subtree", "/api/docs/%2e%2e/%2e%2e/reports"},
		{"encoded separator forges a runtime prefix", "/__gofastr%2Fprivate"},
		{"encoded dot segments climb out of the surface subtree", "/reports/%2e%2e/admin/users"},
		{"mixed-case encoding is not a bypass", "/api/docs/%2E%2E/%2e%2e/reports"},
		{"encoded backslash", `/__gofastr%5Cprivate`},
	} {
		t.Run(tc.name, func(t *testing.T) { assertRoutedPathRefused(t, tc.raw) })
	}
}

func TestRoutedPathKeepsOrdinaryEscapes(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"/reports/quarterly%20review", "/reports/quarterly review"},
		{"/reports/a%2Bb", "/reports/a+b"},
		{"/reports/caf%C3%A9", "/reports/café"},
		{"/reports/", "/reports/"},
		{"/reports", "/reports"},
	} {
		assertRoutedPathOK(t, tc.raw, tc.want)
	}
}

func TestMiddlewareRefusesNonCanonicalPaths(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodGet, "/api/docs/%2e%2e/%2e%2e/embed/dashboard", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d reached=%v, want 400 and no handler", rec.Code, p.reached)
	}
}

func TestSurfacePathIsValidatedLikeReach(t *testing.T) {
	for _, p := range []string{"/auth", "/admin", "/mcp", "/print", "/api/docs", "/"} {
		err := newSurfaceErr(Surface{Name: "s", Screen: testScreen{p}, Origins: []string{"https://acme.example"}})
		if err == nil || !strings.Contains(err.Error(), "Path") {
			t.Fatalf("New(%q) error = %v, want error naming Path", p, err)
		}
	}
}

func TestSurfacePathTrailingSlashStillOwnsItsSubtree(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "reports", Screen: testScreen{"/reports/"}, Origins: []string{"https://acme.example"}})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("surface not found")
	}
	assertMayReach(t, s, "/reports/", []string{"/reports", "/reports/", "/reports/rows"}, nil)
}

func TestAddReservedPrefixesRefusesASurfaceOverAMountedBattery(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "s", Screen: testScreen{"/back-office"}, Origins: []string{"https://acme.example"}})
	if err := h.AddReservedPrefixes("/back-office"); err == nil {
		t.Fatal("AddReservedPrefixes accepted a prefix a surface already sits on")
	}
	if err := h.AddReservedPrefixes("/somewhere-else"); err != nil {
		t.Fatalf("AddReservedPrefixes(unrelated) = %v, want nil", err)
	}
}

func TestRoutedPathRefusesSeparatorDecoding(t *testing.T) {
	refused := []string{
		`/reports/a\b`, "/reports/a%5cb", "/reports/row%2f42",
		"/reports/..%2fadmin", "/__gofastr/plugin%5Cx",
	}
	for _, raw := range refused {
		assertRoutedPathRefused(t, raw)
	}
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, raw := range refused {
		if rec, p := serveGrant(h, http.MethodGet, raw, grant, nil); rec.Code != http.StatusBadRequest || p.reached {
			t.Errorf("GET %q: status=%d reached=%v, want 400 and no handler", raw, rec.Code, p.reached)
		}
	}
	assertRoutedPathOK(t, "/reports/quarterly%20review", "/reports/quarterly review")
	assertRoutedPathOK(t, "/reports/%252e%252e", "/reports/%2e%2e")
}

func TestMayReachBoundaryIsSegmentAligned(t *testing.T) {
	h := newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"},
		Origins: []string{"https://acme.example"}, Reach: []string{"/api/orders"},
	})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("surface missing")
	}
	assertMayReach(t, s, "reports",
		[]string{"/reports", "/reports/42", "/reports/42/rows", "/api/orders", "/api/orders/7"},
		[]string{"/reports-archive", "/Reports/42", "/api", "/api/orders-archive", "/api/ordersx", "/report"},
	)
	mh := middlewareHost(t)
	grant := grantFor(t, mh)
	for _, p := range []string{"/api/posts-archive", "/API/posts"} {
		if rec, pr := serveGrant(mh, http.MethodPost, p, grant, nil); rec.Code != http.StatusForbidden || pr.reached {
			t.Errorf("POST %q: status=%d reached=%v, want 403", p, rec.Code, pr.reached)
		}
	}
}

func TestCSRFExemptAdmitsOnlyDocumentedCases(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		grant, want        bool
	}{
		{"exchange endpoint", http.MethodPost, ExchangePath, false, true},
		{"refresh endpoint", http.MethodPost, RefreshPath, false, true},
		{"surface shell GET", http.MethodGet, "/__gofastr/embed/reports", false, true},
		{"surface shell HEAD", http.MethodHead, "/__gofastr/embed/reports", false, true},
		{"surface content OPTIONS", http.MethodOptions, "/__gofastr/embed/reports/content", false, true},
		{"grant-bearing app POST", http.MethodPost, "/api/invoices/42", true, true},
		{"grant-bearing app DELETE", http.MethodDelete, "/api/invoices/42", true, true},
		{"app route POST, no grant", http.MethodPost, "/api/invoices/42", false, false},
		{"app route PUT, no grant", http.MethodPut, "/api/invoices/42", false, false},
		{"surface prefix POST, no grant", http.MethodPost, "/__gofastr/embed/reports", false, false},
		{"case-variant prefix", http.MethodGet, "/__GOFASTR/embed/reports", false, false},
		{"loader script POST", http.MethodPost, LoaderPath, false, false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.grant {
			req.Header.Set(GrantHeader, "gfsomegrant")
		}
		if got := CSRFExempt(req); got != tc.want {
			t.Errorf("%s %s (%s): CSRFExempt = %v, want %v", tc.method, tc.path, tc.name, got, tc.want)
		}
	}
	if rec, p := serveGrant(middlewareHost(t), http.MethodPost, "/embed/dashboard/data", "forged-grant", nil); rec.Code != http.StatusUnauthorized || p.reached {
		t.Errorf("forged grant: status=%d reached=%v, want 401 and no handler", rec.Code, p.reached)
	}
}

func TestEmbedAcceptsDynamicRoutes(t *testing.T) {
	check := func(routes []string, wantDynamic bool) {
		for _, route := range routes {
			t.Run(route, func(t *testing.T) {
				h := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
				if s, _ := h.Lookup("summary"); s.Dynamic() != wantDynamic {
					t.Errorf("surface %q: Dynamic() = %v, want %v", route, s.Dynamic(), wantDynamic)
				}
			})
		}
	}
	check([]string{"/reports/:id", "/reports/:id:int", "/teams/{team}/summary", "/catalog/{slug:string}", "/files/{p...}"}, true)
	check([]string{"/reports/monthly", "/teams/overview/", "/catalog/customer-summary"}, false)
}

func TestDynamicRouteCannotCoverReserved(t *testing.T) {
	for _, route := range []string{"/:section/summary", "/{section}", "/{rest...}", "/auth/:id"} {
		t.Run(route, func(t *testing.T) {
			err := newSurfaceErr(Surface{Name: "summary", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
			if err == nil || !strings.Contains(err.Error(), "framework mounts itself") {
				t.Fatalf("New(%q) = %v, want reserved-prefix refusal", route, err)
			}
		})
	}
	h1 := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{"/reports/:id"}, Origins: []string{"https://customer.example"}})
	if err := h1.AddReservedPrefixes("/reports/admin"); err == nil {
		t.Error("AddReservedPrefixes(/reports/admin) accepted a surface on /reports/:id")
	}
	h2 := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{"/reports/:id:int"}, Origins: []string{"https://customer.example"}})
	if err := h2.AddReservedPrefixes("/reports/admin"); err != nil {
		t.Errorf("AddReservedPrefixes(/reports/admin) beside /reports/:id:int: %v", err)
	}
}

func TestDynamicSurfaceReach(t *testing.T) {
	for route, c := range map[string]struct{ in, out []string }{
		"/reports/:id":          {[]string{"/reports/42", "/reports/42/export", "/reports/abc"}, []string{"/reports", "/reports/", "/reports-x/42", "/other/42"}},
		"/teams/{team}/summary": {[]string{"/teams/red/summary", "/teams/red/summary/rows"}, []string{"/teams/red", "/teams/red/other", "/teams//summary"}},
		"/reports/:id:int":      {[]string{"/reports/42", "/reports/42/export"}, []string{"/reports/abc", "/reports/abc/export", "/reports/4a"}},
		"/teams/{team:uuid}":    {[]string{"/teams/0f8fad5b-d9cb-469f-a165-70867728950e"}, []string{"/teams/red", "/teams/red/x"}},
		"/files/{p...}":         {[]string{"/files/a", "/files/a/b/c"}, []string{"/files", "/files/", "/filesx/a"}},
	} {
		h := newSurfaceHost(t, Surface{Name: "s", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
		s, _ := h.Lookup("s")
		assertMayReach(t, s, route, c.in, c.out)
	}
}

func TestRouteWithinRefusesEmptySegment(t *testing.T) {
	for pattern, p := range map[string]string{
		"/reports/:id":        "/reports//export",
		"/teams/{team}/x":     "/teams//x",
		"/files/{p...}":       "/files/",
		"/reports/:id/export": "/reports/42",
	} {
		if routeWithin(pattern, p) {
			t.Errorf("routeWithin(%q, %q) = true, want false", pattern, p)
		}
	}
}

func TestNoSurfaceRendersSlashContent(t *testing.T) {
	for _, route := range []string{"/:slug", "/:slug:alpha", "/:c:alnum", "/{p...}", "/:p*", "/:id:int", "/:id:uuid"} {
		host, err := New(Config{
			Surfaces:  []Surface{{Name: "s", Screen: testScreen{route}, Origins: []string{"https://customer.example"}}},
			BurnStore: NewMemoryBurnStore(),
		})
		if err != nil {
			continue
		}
		if s, _ := host.Lookup("s"); routeWithin(s.Path(), "/content") {
			t.Errorf("New(%q) accepted a surface that renders /content", route)
		}
	}
}

func TestRoutesOverlapEitherWay(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/reports/:id:int", "/reports/admin", false},
		{"/reports/admin", "/reports/:id:int", false},
		{"/reports/:id:int", "/reports/7", true},
		{"/reports/7", "/reports/:id:int", true},
		{"/reports/:id", "/reports/admin", true},
		{"/reports/:id:int", "/reports/:slug:alpha", true},
	} {
		if got := routesOverlap(c.a, c.b); got != c.want {
			t.Errorf("routesOverlap(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestEmbedAcceptsLiteralBraceRoutes(t *testing.T) {
	for _, route := range []string{"/reports/rev{1}", "/reports/{}", "/reports/a:b"} {
		t.Run(route, func(t *testing.T) {
			application := app.NewApp("literal")
			screen := app.NewScreen(route, app.NewContextComponent(func(context.Context) render.HTML { return "static" }))
			application.RegisterScreen(screen, nil)
			if got, params, ok := application.Router.Resolve(route); !ok || got != screen || len(params) != 0 {
				t.Fatalf("router does not treat %q as static: ok=%v params=%v", route, ok, params)
			}
			if _, _, ok := application.Router.Resolve("/reports/other"); ok {
				t.Fatalf("router matched /reports/other against %q", route)
			}
			h := newSurfaceHost(t, Surface{Name: "literal", Screen: screen, Origins: []string{"https://customer.example"}})
			if s, _ := h.Lookup("literal"); s.Dynamic() || s.MayReach("/reports/other") {
				t.Errorf("literal route %q treated as pattern: Dynamic=%v", route, s.Dynamic())
			}
		})
	}
}

func TestSurfaceCarriesAScreenNotAPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		screen  Screen
		wantErr string
	}{
		{"nil screen is a boot error", nil, "Screen is required"},
		{"root route reaches the whole app", testScreen{"/"}, "whole app"},
		{"reserved prefix is rejected", testScreen{"/auth"}, "covers"},
		{"another reserved prefix", testScreen{"/admin"}, "covers"},
		{"relative route is rejected", testScreen{"reports"}, "absolute app route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newSurfaceErr(Surface{Name: "reports", Screen: tc.screen, Origins: []string{"https://acme.example"}})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("New(%s) = %v, want error mentioning %q", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestSurfaceScreenRouteIsResolvedAndReachable(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "reports", Screen: testScreen{"/reports/"}, Origins: []string{"https://acme.example"}})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("Lookup(reports) miss")
	}
	if s.Path() != "/reports" {
		t.Fatalf("Path() = %q, want /reports", s.Path())
	}
	assertMayReach(t, s, "reports", []string{"/reports/42"}, []string{"/reports-archive"})
	if s.Screen == nil || s.Screen.RoutePath() != "/reports/" {
		t.Errorf("Screen = %v, want retained screen with RoutePath /reports/", s.Screen)
	}
}

func TestWidgetReachNeedsTheHook(t *testing.T) {
	get := func(h *Host, p string) (int, bool) {
		rec, pr := serveGrant(h, http.MethodGet, "/", grantFor(t, h), func(r *http.Request) { r.URL.Path = p })
		return rec.Code, pr.reached
	}
	if code, reached := get(middlewareHost(t), "/core-ui/widget/w/state"); code != http.StatusForbidden || reached {
		t.Errorf("no hook: status=%d reached=%v, want 403", code, reached)
	}
	var asked []string
	hooked := middlewareHost(t)
	hooked.SetWidgetReach(func(name, surfacePath string) bool {
		asked = append(asked, name+"@"+surfacePath)
		return name != "v"
	})
	if code, reached := get(hooked, "/core-ui/widget/w/state"); code != http.StatusOK || !reached {
		t.Errorf("hooked widget: status=%d reached=%v, want 200", code, reached)
	}
	for _, p := range []string{
		"/core-ui/widget/v/state", "/core-ui/widget/w/rpc", "/core-ui/widget/v/../w/state",
		"/core-ui/widget/w", "/core-ui/widget//state", "/core-ui/widget/w/state/",
		"/state", "/w/state", "/other/widget/w/state",
	} {
		if code, reached := get(hooked, p); code == http.StatusOK || reached {
			t.Errorf("%s: status=%d reached=%v, want refusal", p, code, reached)
		}
	}
	if len(asked) < 1 || asked[0] != "w@"+hooked.surfaces["dashboard"].path {
		t.Errorf("hook calls %q, want first to name w on surface path", asked)
	}
}

func TestGrantRuntimeReachIsAllowlist(t *testing.T) {
	h := middlewareHost(t)
	for _, ok := range []string{
		"/__gofastr/action", "/__gofastr/sse", "/__gofastr/runtime.js",
		"/__gofastr/widgets", "/__gofastr/widget/dashboard-table",
		"/__gofastr/comp/ui/card.css", "/__gofastr/runtime/signals.js",
		"/__gofastr/embed-refresh", "/__gofastr/embed/dashboard/content",
	} {
		if code, reached := grantStatus(t, h, ok); !reached {
			t.Errorf("%s answered %d; expected allowlisted runtime endpoint", ok, code)
		}
	}
	for _, denied := range []string{
		"/__gofastr/rtc", "/__gofastr/rtc/room", "/__gofastr/desktop/manifest.json",
		"/__gofastr/plugin/host/pluginhost.js", "/__gofastr/t/vendor",
		"/__gofastr/session", "/__gofastr/private", "/__gofastr/actionx", "/__gofastr/widgetsx",
	} {
		if code, reached := grantStatus(t, h, denied); reached || code != http.StatusForbidden {
			t.Errorf("%s answered %d (reached=%v), want 403", denied, code, reached)
		}
	}
}

func TestGrantRefusedAtReservedPrefix(t *testing.T) {
	h := middlewareHost(t)
	if err := h.AddReservedPrefixes("/__gofastr/widget/private", "/__gofastr/rtc"); err != nil {
		t.Fatalf("AddReservedPrefixes: %v", err)
	}
	for _, p := range []string{"/__gofastr/widget/private", "/__gofastr/widget/private/x", "/__gofastr/rtc"} {
		if code, reached := grantStatus(t, h, p); reached || code != http.StatusForbidden {
			t.Errorf("%s answered %d (reached=%v), want 403", p, code, reached)
		}
	}
	if _, reached := grantStatus(t, h, "/__gofastr/widget/public"); !reached {
		t.Error("sibling of reserved prefix was refused")
	}
}

func TestSweepEmbedSurfaceNameIsBounded(t *testing.T) {
	mk := func(name string) error {
		return newSurfaceErr(Surface{Name: name, Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}})
	}
	if err := mk(strings.Repeat("a", 64)); err != nil {
		t.Fatalf("64-byte name: %v", err)
	}
	if err := mk(strings.Repeat("a", 65)); err == nil {
		t.Fatal("65-byte surface name booted")
	}
}

type countingStore struct {
	BurnStore
	burns atomic.Int32
}

func (s *countingStore) Burn(ctx context.Context, id, grant string, expires time.Time) (string, bool, error) {
	s.burns.Add(1)
	return s.BurnStore.Burn(ctx, id, grant, expires)
}

func TestSweepEmbedUnverifiedNonceNeverReachesTheStore(t *testing.T) {
	store := &countingStore{BurnStore: NewMemoryBurnStore()}
	h := testHost(t, func(c *Config) { c.BurnStore = store })
	forged, err := MintNonce([]byte("not-the-host-key-not-the-host-k"), "dashboard", "u-1", "https://acme.com", nil, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"", "garbage", NoncePrefix + "e30.AAAA", forged} {
		if _, err := h.Exchange(context.Background(), tok, "https://acme.com"); err == nil {
			t.Fatalf("Exchange(%q) succeeded", tok)
		}
	}
	if n := store.burns.Load(); n != 0 {
		t.Fatalf("%d unverified nonce(s) reached the burn store", n)
	}
}

func TestSweepEmbedMiddlewareWithoutKeysAnswers503(t *testing.T) {
	h, err := New(Config{
		Surfaces:  []Surface{{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://acme.com"}}},
		BurnStore: NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", "emg_anything.x", nil); rec.Code != http.StatusServiceUnavailable || p.reached {
		t.Fatalf("keyless host answered %d (reached=%v), want 503", rec.Code, p.reached)
	}
}

func TestSweepEmbedWithGrantHoldsOnlyItsScopes(t *testing.T) {
	held, ok := access.HeldScopes(WithGrant(context.Background(), Grant{Surface: "s", Origin: "https://a.com", Scopes: []string{"read"}}))
	if !ok || len(held) != 1 || string(held[0]) != "read" {
		t.Fatalf("held scopes = %v, %v; want [read]", held, ok)
	}
	if _, ok := access.HeldScopes(WithGrant(context.Background(), Grant{Surface: "s", Origin: "https://a.com"})); !ok {
		t.Fatal("grant with no scopes left request unrestricted")
	}
}

func TestSweepEmbedIdenticalGrantReplayIsAReplay(t *testing.T) {
	eachBurnStore(t, func(t *testing.T, s BurnStore) {
		exp := time.Now().Add(time.Hour)
		if _, replay := mustBurn(t, s, "n1", "same", exp); replay {
			t.Fatal("first burn reported replay")
		}
		if got, replay := mustBurn(t, s, "n1", "same", exp); !replay || got != "same" {
			t.Fatalf("second burn = %q (replay=%v), want stored grant as replay", got, replay)
		}
	})
}

type vanishingExec struct {
	*sql.DB
	table  string
	vanish bool
}

type noRowsAffected struct{ sql.Result }

func (noRowsAffected) RowsAffected() (int64, error) { return 0, errors.New("unsupported") }

func (e *vanishingExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := e.DB.ExecContext(ctx, q, args...)
	if err != nil || !strings.HasPrefix(q, "INSERT") {
		return res, err
	}
	if e.vanish {
		if _, err := e.DB.ExecContext(ctx, `DELETE FROM `+e.table); err != nil {
			return nil, err
		}
	}
	return noRowsAffected{res}, nil
}

func TestSweepEmbedSQLBurnWithoutRowsAffected(t *testing.T) {
	base := newSQLiteBurnStore(t)
	raw := base.db.(*sql.DB)
	keep := &SQLBurnStore{db: &vanishingExec{DB: raw, table: base.table}, table: base.table}
	if got, _ := mustBurn(t, keep, "n1", "grant-1", time.Now().Add(time.Hour)); got != "grant-1" {
		t.Fatalf("claim = %q, want grant-1", got)
	}
	if got, replay := mustBurn(t, keep, "n1", "grant-2", time.Now().Add(time.Hour)); got != "grant-1" || !replay {
		t.Fatalf("replay = %q, %v; want grant-1 as replay", got, replay)
	}
	gone := &SQLBurnStore{db: &vanishingExec{DB: raw, table: base.table, vanish: true}, table: base.table}
	if got, replay := mustBurn(t, gone, "n2", "grant-3", time.Now().Add(time.Hour)); got != "" || !replay {
		t.Fatalf("vanished row = %q, replay=%v; want spent", got, replay)
	}
}

func TestSweepEmbedReplayReportsTheStoredExpiry(t *testing.T) {
	h := testHost(t)
	start := time.Now()
	h.now = func() time.Time { return start }
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")
	h.now = func() time.Time { return start.Add(5 * time.Second) }
	again := mustExchange(t, h, tok, "https://acme.com")
	if !again.Replay || !again.Expires.Equal(first.Expires) {
		t.Fatalf("replay = %+v, want stored expiry %v", again, first.Expires)
	}
}

func TestSweepEmbedLiveCredentialsFollowTheConfig(t *testing.T) {
	store := NewMemoryBurnStore()
	h := testHost(t, func(c *Config) { c.BurnStore = store })
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	res := mustExchange(t, h, tok, "https://acme.com")
	delisted := testHost(t, func(c *Config) {
		c.BurnStore = store
		c.Surfaces[0].Origins = []string{"https://other.example"}
	})
	delisted.now = func() time.Time { return time.Now().Add(90 * time.Second) }
	if got, err := delisted.Exchange(context.Background(), tok, "https://acme.com"); err == nil || got.Grant != "" {
		t.Fatalf("expired nonce for de-listed origin got %+v", got)
	}
	gone := testHost(t, func(c *Config) { c.Surfaces[0].Name = "other" })
	if _, err := gone.VerifyGrant(context.Background(), res.Grant); err == nil {
		t.Fatal("grant for removed surface still verified")
	}
}

func TestSweepEmbedRefreshExpiryNeverPassesTheDeadline(t *testing.T) {
	h := testHost(t)
	now := time.Now()
	deadline := time.Unix(now.Add(time.Minute).Unix(), 0)
	tok, err := MintGrant(h.grantKey, Nonce{Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com"}, 30*time.Second, deadline, now)
	if err != nil {
		t.Fatal(err)
	}
	next, err := h.Refresh(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if next.Expires.After(deadline) {
		t.Fatalf("refreshed expiry %v is past deadline %v", next.Expires, deadline)
	}
}

func TestSweepEmbedNormalizeOriginRefusesMalformedHosts(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"https://acme.com:0", "https://acme.com:65536", "https://acme.com.",
		"https://" + strings.Repeat("a.", 126) + "com", "https://" + strings.Repeat("a", 64) + ".com",
		"https://-acme.com", "https://acme-.com",
	})
	if _, err := NormalizeOrigin("https://" + strings.Repeat("a", 63) + ".com:65535"); err != nil {
		t.Errorf("63-byte label on port 65535: %v", err)
	}
}

func TestSweepEmbedOneBadSourceOriginFailsTheCustomer(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com", "https://*.acme.com"}}}
	if got, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme"); err == nil {
		t.Fatalf("list with one invalid origin served %v", got)
	}
}

func TestSweepEmbedEmptyTenantInstallsNoTenant(t *testing.T) {
	h := testHost(t, func(c *Config) { c.ResolveTenant = func(context.Context, string) (string, error) { return "", nil } })
	if _, has := handler.GetTenant(captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))); has {
		t.Fatal("empty resolved tenant was installed as a tenant")
	}
}

func TestSweepEmbedEveryFrameworkPrefixIsReserved(t *testing.T) {
	for _, p := range []string{"/mcp", "/openapi.json", "/api/docs", "/api/llm.md", "/.debug", "/auth", "/admin", "/print", "/semantic", "/metrics"} {
		if err := newSurfaceErr(Surface{Name: "d", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}, Reach: []string{p}}); err == nil {
			t.Errorf("Reach %q booted", p)
		}
	}
}

func TestSweepEmbedAddReservedPrefixesChecksReach(t *testing.T) {
	h := testHost(t, func(c *Config) { c.Surfaces[0].Reach = []string{"/back-office/api"} })
	if err := h.AddReservedPrefixes("/back-office"); err == nil {
		t.Fatal("AddReservedPrefixes accepted a prefix a Reach entry sits under")
	}
}

func TestSweepEmbedVerifyGrantRequiresAnOrigin(t *testing.T) {
	now := time.Now()
	for _, c := range []grantClaims{
		{Surface: "dashboard", Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(2 * time.Hour).Unix()},
		{Origin: "https://acme.com", Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(2 * time.Hour).Unix()},
	} {
		tok, err := sign(GrantPrefix, testGrantKey, c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyGrant(testGrantKey, tok, now); !errors.Is(err, ErrMalformed) {
			t.Errorf("grant %+v verified with err %v, want ErrMalformed", c, err)
		}
	}
}

func TestSweepEmbedCSRFExemptReadsAnEmptyMethodAsGET(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, SurfacePrefix+"dashboard", nil)
	r.Method = ""
	if !CSRFExempt(r) {
		t.Fatal("empty method was not exempt under surface prefix")
	}
}

func TestSweepEmbedMayReachCleansADirectCallersPath(t *testing.T) {
	s, _ := testHost(t).Lookup("dashboard")
	assertMayReach(t, s, "dashboard", nil, []string{"/embed/dashboard/../../admin/users", "/api/posts/../../admin"})
}

func TestSweepEmbedCSRFExemptJudgesTheCleanedPath(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.URL.Path = SurfacePrefix + "../../admin/delete"
	if CSRFExempt(r) {
		t.Fatal("traversal out of surface prefix was exempt")
	}
}

func TestSweepEmbedReachCoveringAReservedPrefixFailsBoot(t *testing.T) {
	if err := newSurfaceErr(Surface{Name: "d", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}, Reach: []string{"/api"}}); err == nil {
		t.Fatal(`Reach "/api", which covers /api/docs, booted`)
	}
}

func TestNonceRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "user-7", "https://ACME.com/", []string{"read"}, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if !strings.HasPrefix(tok, NoncePrefix) {
		t.Fatalf("nonce %q missing %q prefix", tok, NoncePrefix)
	}
	n, err := VerifyNonce(testNonceKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	if n.Surface != "dash" || n.Subject != "user-7" || n.Origin != "https://acme.com" || n.ID == "" {
		t.Fatalf("claims round-tripped wrong: %+v", n)
	}
}

func TestNonceIDsAreUnique(t *testing.T) {
	now := time.Now()
	seen := map[string]bool{}
	for range 200 {
		tok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
		if err != nil {
			t.Fatalf("MintNonce: %v", err)
		}
		n, err := VerifyNonce(testNonceKey, tok, now)
		if err != nil {
			t.Fatalf("VerifyNonce: %v", err)
		}
		if seen[n.ID] {
			t.Fatalf("nonce id %q repeated", n.ID)
		}
		seen[n.ID] = true
	}
}

func TestNonceRejectsTamperingAndWrongKey(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "user-7", "https://acme.com", []string{"read"}, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if _, err := VerifyNonce([]byte("some-other-key-some-other-key-32"), tok, now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("wrong key: err = %v, want ErrBadSignature", err)
	}
	body := strings.TrimPrefix(tok, NoncePrefix)
	dot := strings.LastIndexByte(body, '.')
	payload, sig := body[:dot], body[dot+1:]
	flipped := "A" + payload[1:]
	if flipped == payload {
		flipped = "B" + payload[1:]
	}
	if _, err := VerifyNonce(testNonceKey, NoncePrefix+flipped+"."+sig, now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered payload: err = %v, want ErrBadSignature", err)
	}
	for _, bad := range []string{"", "emb_", "emb_nodot", "emb_a.", "emb_.b", tok[4:], "emg_" + body} {
		if _, err := VerifyNonce(testNonceKey, bad, now); err == nil {
			t.Errorf("VerifyNonce(%q) succeeded, want error", bad)
		}
	}
}

func TestNonceExpires(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if _, err := VerifyNonce(testNonceKey, tok, now.Add(59*time.Second)); err != nil {
		t.Fatalf("inside window: %v", err)
	}
	for _, dt := range []time.Duration{time.Minute, 2 * time.Minute} {
		if _, err := VerifyNonce(testNonceKey, tok, now.Add(dt)); !errors.Is(err, ErrExpired) {
			t.Fatalf("+%v: err = %v, want ErrExpired", dt, err)
		}
	}
}

func TestNonceAndGrantAreNotInterchangeable(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	nonceTok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	n, err := VerifyNonce(testNonceKey, nonceTok, now)
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	grantTok, err := MintGrant(testGrantKey, n, time.Hour, now.Add(24*time.Hour), now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	if _, err := VerifyGrant(testGrantKey, nonceTok, now); err == nil {
		t.Error("nonce verified as grant")
	}
	if _, err := VerifyNonce(testNonceKey, grantTok, now); err == nil {
		t.Error("grant verified as nonce")
	}
	shared := []byte("shared-key-shared-key-shared-k32")
	sharedNonce, err := MintNonce(shared, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	swapped := GrantPrefix + strings.TrimPrefix(sharedNonce, NoncePrefix)
	if _, err := VerifyGrant(shared, swapped, now); err == nil {
		t.Error("re-prefixing a nonce produced a valid grant under a shared key")
	}
}

func TestGrantRoundTripAndScopes(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	src := Nonce{Surface: "dash", Subject: "u-1", Scopes: []string{"read", "comment"}, Origin: "https://acme.com", ID: "abc"}
	tok, err := MintGrant(testGrantKey, src, time.Hour, now.Add(24*time.Hour), now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	if !strings.HasPrefix(tok, GrantPrefix) {
		t.Fatalf("grant %q missing %q prefix", tok, GrantPrefix)
	}
	g, err := VerifyGrant(testGrantKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	if g.Surface != "dash" || g.Subject != "u-1" || g.Origin != "https://acme.com" ||
		!g.HasScope("read") || !g.HasScope("comment") || g.HasScope("admin") {
		t.Fatalf("grant claims wrong: %+v", g)
	}
	if _, err := VerifyGrant(testGrantKey, tok, now.Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("at expiry: err = %v, want ErrExpired", err)
	}
}

func TestMintRejectsBadOriginAndMissingKey(t *testing.T) {
	now := time.Now()
	if _, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com/dash", nil, time.Minute, now); err == nil {
		t.Error("minting for origin with path succeeded")
	}
	if _, err := MintNonce(nil, "dash", "u", "https://acme.com", nil, time.Minute, now); err == nil {
		t.Error("minting with no key succeeded")
	}
	if _, err := MintGrant(nil, Nonce{Surface: "dash", Origin: "https://acme.com"}, time.Minute, now.Add(time.Hour), now); err == nil {
		t.Error("minting grant with no key succeeded")
	}
}

func TestVerifyNonceRejectsAClaimsWithARequiredFieldMissing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	base := nonceClaims{
		Surface: "dashboard", Subject: "u-1", Scopes: []string{"read"},
		Origin: "https://acme.com", ID: "nonce-id-abc", Expires: now.Add(time.Minute).Unix(),
	}
	for _, tc := range []struct {
		name  string
		blank func(*nonceClaims)
	}{
		{"empty surface", func(c *nonceClaims) { c.Surface = "" }},
		{"empty id", func(c *nonceClaims) { c.ID = "" }},
		{"empty origin", func(c *nonceClaims) { c.Origin = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.blank(&c)
			tok, err := sign(NoncePrefix, testNonceKey, c)
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			if _, err := VerifyNonce(testNonceKey, tok, now); !errors.Is(err, ErrMalformed) {
				t.Fatalf("VerifyNonce(%s): err = %v, want ErrMalformed", tc.name, err)
			}
		})
	}
}

func TestMintGrantClampsExpiryToDeadline(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	deadline := now.Add(time.Minute)
	n := Nonce{Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com", Scopes: []string{"read"}}
	tok, err := MintGrant(testGrantKey, n, 15*time.Minute, deadline, now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	g, err := VerifyGrant(testGrantKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	if g.Expires.After(deadline) || !g.Deadline.Equal(deadline) {
		t.Fatalf("Expires=%v Deadline=%v, want clamped to %v", g.Expires, g.Deadline, deadline)
	}
}

func TestRefreshRefusesAGrantPastItsDeadline(t *testing.T) {
	h := testHost(t)
	now := time.Now()
	tok, err := sign(GrantPrefix, testGrantKey, grantClaims{
		Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com", Scopes: []string{"read"},
		Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(-time.Second).Unix(),
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := h.Refresh(context.Background(), tok); !errors.Is(err, ErrGrantExhausted) {
		t.Fatalf("Refresh past deadline: err = %v, want ErrGrantExhausted", err)
	}
}

func TestHost_VerifiesGrantFromPreviousKey(t *testing.T) {
	oldKey := []byte("old-grant-key-aaaaaaaaaaaaaaaaaaaaaaaa")
	newKey := []byte("new-grant-key-bbbbbbbbbbbbbbbbbbbbbbbb")
	now := time.Now()
	n := Nonce{Surface: "s", Subject: "u", Origin: "https://example.test", ID: "n1", Expires: now.Add(time.Minute)}
	token, err := MintGrant(oldKey, n, 15*time.Minute, now.Add(12*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{}
	h.SetKeys([]byte("nonce-key-cccccccccccccccccccccccccc"), newKey)
	if _, err := h.verifyGrant(token, now); err == nil {
		t.Fatal("grant verified before previous key was installed")
	}
	h.SetPreviousKeys(nil, [][]byte{oldKey})
	if _, err := h.verifyGrant(token, now); err != nil {
		t.Fatalf("grant from previous key failed: %v", err)
	}
	bogus, err := MintGrant([]byte("unrelated-key-dddddddddddddddddddddddd"), n, time.Minute, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.verifyGrant(bogus, now); err == nil {
		t.Fatal("grant signed by unknown key verified")
	}
}

func TestHost_VerifiesNonceFromPreviousKey(t *testing.T) {
	oldKey := []byte("old-nonce-key-aaaaaaaaaaaaaaaaaaaaaaaa")
	newKey := []byte("new-nonce-key-bbbbbbbbbbbbbbbbbbbbbbbb")
	now := time.Now()
	token, err := MintNonce(oldKey, "s", "u", "https://example.test", nil, time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{}
	h.SetKeys(newKey, []byte("grant-key-cccccccccccccccccccccccccc"))
	if _, err := h.verifyNonce(token, now); err == nil {
		t.Fatal("nonce verified before previous key was installed")
	}
	h.SetPreviousKeys([][]byte{oldKey}, nil)
	if _, err := h.verifyNonce(token, now); err != nil {
		t.Fatalf("nonce from previous key failed: %v", err)
	}
}

func TestRefreshKeepsDeadlineAndScopes(t *testing.T) {
	ctx := context.Background()
	wide := testHost(t)
	narrow := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read"} })
	res := mustExchange(t, wide, mustMintNonce(t, wide, "dashboard", "u-1", "https://acme.com", nil), "https://acme.com")
	orig, err := narrow.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant on narrow host: %v", err)
	}
	next, err := narrow.Refresh(ctx, res.Grant)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	rolled, err := narrow.VerifyGrant(ctx, next.Token)
	if err != nil {
		t.Fatalf("VerifyGrant(refreshed): %v", err)
	}
	if !rolled.Deadline.Equal(orig.Deadline) || !rolled.HasScope("read") || rolled.HasScope("comment") {
		t.Fatalf("rolled=%+v orig.Deadline=%v, want unchanged deadline and [read]", rolled, orig.Deadline)
	}
}

func recheckOriginHost(t *testing.T, src OriginSource, resolvers bool) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"},
		Origins: []string{"https://static.example"}, Scopes: []string{"read", "write"},
	}, func(c *Config) {
		c.OriginSource = src
		if resolvers {
			c.Resolve = func(_ context.Context, s string) (any, error) { return s, nil }
			c.ResolveTenant = func(context.Context, string) (string, error) { return "t-1", nil }
		}
	})
}

func TestRecheckFailsWhenOriginRevoked(t *testing.T) {
	for _, tc := range []struct {
		name, subject string
		resolvers     bool
	}{
		{"with_resolvers", "u-7", true},
		{"without_resolvers", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const customer = "https://shop.acme.example"
			src := &liveSource{origins: map[string]bool{customer: true}}
			h := recheckOriginHost(t, src, tc.resolvers)
			res := mustExchange(t, h, mustMintNonce(t, h, "reports", tc.subject, customer, nil), customer)
			held := captureGrantCtx(t, h, "/__gofastr/sse", res.Grant)

			if _, ok := handler.RecheckPrincipal(held); !ok {
				t.Fatal("RecheckPrincipal failed while origin is allowed")
			}
			src.err = errors.New("origin store down")
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed while OriginSource errored")
			}
			src.err = nil
			delete(src.origins, customer)
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed after origin was revoked")
			}
		})
	}
}

func TestGrantMiddlewareRefusesForeignOrigin(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	send := func(origins ...string) (int, bool) {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", grant, func(r *http.Request) {
			for _, o := range origins {
				r.Header.Add("Origin", o)
			}
		})
		return rec.Code, p.reached
	}
	if code, reached := send(); code != http.StatusOK || !reached {
		t.Fatalf("absent Origin: status=%d reached=%v, want 200", code, reached)
	}
	if code, reached := send("http://example.com"); code != http.StatusOK || !reached {
		t.Fatalf("same-host Origin: status=%d reached=%v, want 200", code, reached)
	}
	for name, origins := range map[string][]string{
		"foreign":   {"https://evil.example"},
		"null":      {"null"},
		"duplicate": {"http://example.com", "https://evil.example"},
		"framing":   {"https://shop.acme.com"},
	} {
		if code, reached := send(origins...); code != http.StatusForbidden || reached {
			t.Errorf("SECURITY: [embed] %s Origin=%v: status=%d reached=%v, want 403", name, origins, code, reached)
		}
	}
}

func TestGrantHeaderSmugglingRefused(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodPost, "/api/posts", "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
	})
	if rec.Code != http.StatusOK || !p.reached || !p.sawCookie {
		t.Fatalf("ordinary request: status=%d reached=%v cookie=%v", rec.Code, p.reached, p.sawCookie)
	}
	for name, vals := range map[string][]string{
		"empty_then_forged": {"", "forged-grant"},
		"empty_then_valid":  {"", grant},
		"valid_then_forged": {grant, "forged-grant"},
		"two_valid":         {grant, grant},
	} {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", "", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
			for _, v := range vals {
				r.Header.Add(GrantHeader, v)
			}
		})
		if rec.Code != http.StatusUnauthorized || p.reached {
			t.Errorf("SECURITY: [embed] Middleware %s: status=%d reached=%v sawCookie=%v, want 401", name, rec.Code, p.reached, p.sawCookie)
		}
	}
	rec, p = serveProbe(h.RequireScope("admin"), http.MethodPost, "/api/posts", "", func(r *http.Request) {
		r.Header.Add(GrantHeader, "")
		r.Header.Add(GrantHeader, grant)
	})
	if rec.Code != http.StatusForbidden || p.reached {
		t.Errorf("SECURITY: [embed] RequireScope leading-empty: status=%d reached=%v, want 403", rec.Code, p.reached)
	}
}

func assertNormalizeMap(t *testing.T, cases map[string]string) {
	t.Helper()
	for in, want := range cases {
		if got, err := NormalizeOrigin(in); err != nil || got != want {
			t.Errorf("NormalizeOrigin(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
}

func assertNormalizeErrs(t *testing.T, bad []string) {
	t.Helper()
	for _, in := range bad {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("NormalizeOrigin(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizeOriginCanonicalizes(t *testing.T) {
	assertNormalizeMap(t, map[string]string{
		"https://acme.com": "https://acme.com", "https://acme.com/": "https://acme.com",
		"https://ACME.com": "https://acme.com", "HTTPS://Acme.Com/": "https://acme.com",
		"https://acme.com:443": "https://acme.com", "http://acme.com:80": "http://acme.com",
		"https://acme.com:8443": "https://acme.com:8443", "http://localhost:3000": "http://localhost:3000",
		"https://[::1]:8443": "https://[::1]:8443", "https://[::1]": "https://[::1]",
	})
}

func TestNormalizeOriginRejectsNonOrigins(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"", "   ", "acme.com", "//acme.com", "ftp://acme.com", "https://",
		"https://*.acme.com", "*", "https://user@acme.com", "https://user:pw@acme.com",
		"https://acme.com/dashboard", "https://acme.com/?a=1", "https://acme.com#frag", "https:acme.com",
	})
}

func TestOriginSetRequiresAtLeastOne(t *testing.T) {
	if _, err := newOriginSet(nil); err == nil {
		t.Fatal("empty allowlist must be an error")
	}
}

func TestOriginSetMatchesNormalized(t *testing.T) {
	s, err := newOriginSet([]string{"https://acme.com/", "https://ACME.com:443", "http://localhost:3000"})
	if err != nil {
		t.Fatalf("newOriginSet: %v", err)
	}
	if got := s.List(); len(got) != 2 {
		t.Fatalf("duplicate spellings must collapse: got %v", got)
	}
	for _, ok := range []string{"https://acme.com", "https://acme.com/", "https://ACME.COM", "http://localhost:3000/"} {
		if !s.Has(ok) {
			t.Errorf("Has(%q) = false, want true", ok)
		}
	}
	for _, no := range []string{"http://acme.com", "https://evil.com", "https://acme.com.evil.com", "https://sub.acme.com", "garbage"} {
		if s.Has(no) {
			t.Errorf("Has(%q) = true, want false", no)
		}
	}
}

func TestNormalizeOriginMatchesBrowserSerialization(t *testing.T) {
	assertNormalizeMap(t, map[string]string{
		"https://[0:0:0:0:0:0:0:1]": "https://[::1]", "https://[::1]": "https://[::1]",
		"https://[0:0:0:0:0:0:0:1]:8443": "https://[::1]:8443", "https://acme.com:0443": "https://acme.com",
		"https://acme.com:00080": "https://acme.com:80", "http://acme.com:0080": "http://acme.com",
		"http://127.0.0.1:8088": "http://127.0.0.1:8088",
	})
	assertNormalizeErrs(t, []string{
		"https://127.1", "https://2130706433", "https://0177.0.0.1",
		"https://acme.com:0", "https://acme.com:65536", "https://acme.com:99999",
	})
}

func TestNormalizeOriginIdempotent(t *testing.T) {
	for _, in := range []string{
		"https://acme.com", "HTTPS://Acme.Com:443/", "http://acme.com:0080", "https://acme.com:8443",
		"http://localhost:3000", "http://127.0.0.1:8088", "https://[::1]",
		"https://[0:0:0:0:0:0:0:1]:8443", "https://[2001:DB8::1]", "https://[2001:db8:0:0:1:0:0:1]:443",
		"http://[fe80::1]", "https://[::7f00:1]", "https://[::ffff:127.0.0.1]",
		"https://[::FFFF:7f00:1]", "https://[::ffff:10.0.0.1]:8443", "https://xn--80ak6aa92e.com",
	} {
		once, err := NormalizeOrigin(in)
		if err != nil {
			continue
		}
		if twice, err := NormalizeOrigin(once); err != nil || twice != once {
			t.Errorf("NormalizeOrigin(%q) = %q -> (%q, %v)", in, once, twice, err)
		}
	}
}

func TestNormalizeOriginRefusesIPv4Mapped(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"https://[::ffff:127.0.0.1]", "https://[::FFFF:7f00:1]", "http://[0:0:0:0:0:ffff:a00:1]:8080",
	})
}

func assertOriginSetsReject(t *testing.T, base []string, badEntries []string) {
	t.Helper()
	for _, bad := range badEntries {
		in := append(append([]string(nil), base...), bad)
		if _, err := newOriginSet(in); err == nil {
			t.Errorf("static allowlist accepted %q", bad)
		}
		if _, err := buildCustomerOriginSet(in); err == nil {
			t.Errorf("customer origin set accepted %q", bad)
		}
	}
}

func TestOriginFamiliesNeverCrossMatch(t *testing.T) {
	assertOriginSetsReject(t, []string{"https://acme.com"}, []string{
		"https://bücher.example", "https://İ.example", "https://K.example",
		"https://acme.com.", "https://.acme.com", "https://acme..com",
		"https://_unders.example", "https://[fe80::1%25eth0]", "https://*.acme.com",
		"https://acme.com:0", "https://acme.com:65536", "https://user:pw@acme.com",
		"https://acme.com/path", "https://acme.com/?q=1#f",
	})
	set, err := newOriginSet([]string{"https://xn--80ak6aa92e.com"})
	if err != nil {
		t.Fatalf("punycode entry rejected: %v", err)
	}
	for _, cand := range []string{"null", "", "https://bücher.example", "https://xn--80ak6aa92e.com.evil.com"} {
		if set.Has(cand) {
			t.Errorf("candidate %q matched allowlist", cand)
		}
	}
	if !set.Has("https://XN--80AK6AA92E.COM") {
		t.Error("case-folded punycode spelling must match")
	}
}

func TestIPv6SpellingsCollapseToCanonical(t *testing.T) {
	set, err := newOriginSet([]string{"https://[::1]", "https://[0:0:0:0:0:0:0:1]"})
	if err != nil {
		t.Fatalf("newOriginSet: %v", err)
	}
	if got := set.List(); len(got) != 1 {
		t.Fatalf("IPv6 deduped to %d entries (%v), want 1", len(got), got)
	}
	for _, cand := range []string{"https://[0:0:0:0:0:0:0:1]", "https://[::1]", "https://[::1]:443"} {
		if !set.Has(cand) {
			t.Errorf("candidate %q did not match canonical IPv6 entry", cand)
		}
	}
	assertOriginSetsReject(t, nil, []string{"https://[::ffff:127.0.0.1]", "https://[::ffff:7f00:1]"})
	v4only, err := newOriginSet([]string{"https://127.0.0.1"})
	if err != nil {
		t.Fatalf("newOriginSet(v4): %v", err)
	}
	if v4only.Has("https://[::ffff:127.0.0.1]") {
		t.Error("v4-mapped candidate matched unbracketed IPv4 entry")
	}
}

func makeCustomerOrigins(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("https://%s-%03d.example.com", prefix, i))
	}
	return out
}

func TestOriginListIsCappedAtBoot(t *testing.T) {
	err := newSurfaceErr(Surface{Name: "reports", Screen: testScreen{"/reports"}, Origins: makeCustomerOrigins("customer", 300)})
	if err == nil {
		t.Fatal("New accepted 300 origins")
	}
	for _, want := range []string{"frame-ancestors", "300"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
}

func TestOrdinaryOriginListsStillBoot(t *testing.T) {
	for _, n := range []int{1, 10, 50} {
		if err := newSurfaceErr(Surface{Name: "reports", Screen: testScreen{"/reports"}, Origins: makeCustomerOrigins("customer", n)}); err != nil {
			t.Fatalf("New refused %d origins: %v", n, err)
		}
	}
}

func TestNormalizeOriginRefusesNumberEndingHosts(t *testing.T) {
	for origin, ok := range map[string]bool{
		"https://0x7f.0.0.1": false, "https://0x7f000001": false, "https://0X7F000001": false,
		"https://127.1": false, "https://example.123": false, "https://example.0x": false,
		"https://127.0.0.1": true, "https://0x7f.example": true, "https://123.example": true,
		"https://example.x1": true, "https://[::1]": true,
	} {
		if _, err := NormalizeOrigin(origin); (err == nil) != ok {
			t.Errorf("NormalizeOrigin(%q) err = %v, want ok=%v", origin, err, ok)
		}
	}
}

type stubOriginSource struct {
	byCustomer map[string][]string
	notOK      error
	calls      int
}

func (s *stubOriginSource) Origins(_ context.Context, _, customer string) ([]string, error) {
	s.calls++
	if customer == "fails" {
		return nil, s.notOK
	}
	if os, ok := s.byCustomer[customer]; ok {
		return append([]string(nil), os...), nil
	}
	return nil, nil
}

func (s *stubOriginSource) Allows(_ context.Context, _, origin string) (bool, error) {
	for _, list := range s.byCustomer {
		if slices.Contains(list, origin) {
			return true, nil
		}
	}
	return false, nil
}

func TestResolveCustomerOriginsNormalizesAndDeduplicates(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{
		"acme": {"https://acme.com/", "https://ACME.com:443", "https://shop.acme.com"},
	}}
	got, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme")
	if err != nil {
		t.Fatalf("ResolveCustomerOrigins: %v", err)
	}
	want := []string{"https://acme.com", "https://shop.acme.com"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestResolveCustomerOriginsRejectsUntrustedInput(t *testing.T) {
	for _, bad := range []string{"*", "https://*.acme.com", "https://evil.com/path", "https://user:pw@acme.com", "not-a-url"} {
		src := &stubOriginSource{byCustomer: map[string][]string{"acme": {bad}}}
		if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme"); err == nil {
			t.Errorf("source origin %q must be rejected", bad)
		}
	}
}

func TestResolveCustomerOriginsFailsClosedOnUnknownCustomer(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "ghost"); err == nil {
		t.Fatal("unknown customer must fail closed")
	}
}

func TestResolveCustomerOriginsFailsClosedOnEmptyCustomerID(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}, "": {"https://empty-key.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", ""); err == nil || src.calls != 0 {
		t.Fatalf("empty customer id: calls=%d, want error without consulting source", src.calls)
	}
}

func TestResolveCustomerOriginsFailsClosedOnSourceError(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}, notOK: errors.New("db down")}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "fails"); err == nil {
		t.Fatal("source error must fail closed")
	}
}

func TestResolveCustomerOriginsFailsClosedOnOverlongCustomerID(t *testing.T) {
	huge := strings.Repeat("a", maxCustomerIDBytes+1)
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}, huge: {"https://overlong.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", huge); err == nil || src.calls != 0 {
		t.Fatalf("over-long customer id: calls=%d, want error without consulting source", src.calls)
	}
	ok := strings.Repeat("a", maxCustomerIDBytes)
	src2 := &stubOriginSource{byCustomer: map[string][]string{ok: {"https://ok.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src2, "reports", ok); err != nil {
		t.Fatalf("customer id at bound was refused: %v", err)
	}
}

func TestResolveCustomerOriginsCapsPerResponse(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"big": makeCustomerOrigins("c", 300)}}
	err := func() error {
		_, err := ResolveCustomerOrigins(context.Background(), src, "reports", "big")
		return err
	}()
	if err == nil || !strings.Contains(err.Error(), "frame-ancestors") {
		t.Fatalf("cap error = %v, want error naming frame-ancestors", err)
	}
}

func TestResolveCustomerOriginsRejectsNilSource(t *testing.T) {
	if _, err := ResolveCustomerOrigins(context.Background(), nil, "reports", "acme"); err == nil {
		t.Fatal("nil source must error")
	}
}

func TestResolveCustomerOriginsBoundsRawRowCount(t *testing.T) {
	fill := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "https://same.example"
		}
		return out
	}
	src := &stubOriginSource{byCustomer: map[string][]string{"dup": fill(maxSourceRows + 1)}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "dup"); err == nil {
		t.Fatalf("%d duplicate rows were accepted", maxSourceRows+1)
	}
	src2 := &stubOriginSource{byCustomer: map[string][]string{"dup": fill(maxSourceRows)}}
	if _, err := ResolveCustomerOrigins(context.Background(), src2, "reports", "dup"); err != nil {
		t.Fatalf("list at row bound was refused: %v", err)
	}
}

type liveSource struct {
	origins map[string]bool
	err     error
}

func (s *liveSource) Origins(context.Context, string, string) ([]string, error) {
	out := make([]string, 0, len(s.origins))
	for o := range s.origins {
		out = append(out, o)
	}
	return out, nil
}

func (s *liveSource) Allows(_ context.Context, _, origin string) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.origins[origin], nil
}

func sourceHost(t *testing.T, src OriginSource) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"}, Origins: []string{"https://static.example"},
	}, func(c *Config) { c.OriginSource = src })
}

func TestSourceOriginCanObtainAGrantWithoutADeploy(t *testing.T) {
	src := &liveSource{origins: map[string]bool{}}
	h := sourceHost(t, src)
	const newCustomer = "https://shop.acme.example"
	if _, err := h.MintNonce(context.Background(), "reports", "u-1", newCustomer, nil); err == nil {
		t.Fatal("unadded origin should not mint")
	}
	src.origins[newCustomer] = true
	res := mustExchange(t, h, mustMintNonce(t, h, "reports", "u-1", newCustomer, nil), newCustomer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
}

func TestRemovingASourceOriginRevokesInFlightGrants(t *testing.T) {
	const customer = "https://shop.acme.example"
	src := &liveSource{origins: map[string]bool{customer: true}}
	h := sourceHost(t, src)
	res := mustExchange(t, h, mustMintNonce(t, h, "reports", "u-1", customer, nil), customer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err != nil {
		t.Fatalf("grant should verify while live: %v", err)
	}
	delete(src.origins, customer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err == nil {
		t.Fatal("grant kept verifying after origin removal")
	}
}

func TestSourceErrorFailsClosedOnTheGrantPath(t *testing.T) {
	src := &liveSource{origins: map[string]bool{"https://shop.acme.example": true}, err: errors.New("store down")}
	h := sourceHost(t, src)
	_, err := h.MintNonce(context.Background(), "reports", "u-1", "https://shop.acme.example", nil)
	if err == nil || !strings.Contains(err.Error(), "origin source") {
		t.Fatalf("err = %v, want error naming origin source", err)
	}
}

func TestStaticOriginsBypassTheSource(t *testing.T) {
	src := &liveSource{origins: map[string]bool{}, err: errors.New("must not be consulted")}
	if _, err := sourceHost(t, src).MintNonce(context.Background(), "reports", "u-1", "https://static.example", nil); err != nil {
		t.Fatalf("boot-listed origin consulted the source: %v", err)
	}
}

func TestSourceOriginsAreComparedCanonically(t *testing.T) {
	h := sourceHost(t, &liveSource{origins: map[string]bool{"https://shop.acme.example": true}})
	for _, spelling := range []string{
		"https://shop.acme.example", "https://shop.acme.example/",
		"https://SHOP.acme.example", "https://shop.acme.example:443",
	} {
		if _, err := h.MintNonce(context.Background(), "reports", "u-1", spelling, nil); err != nil {
			t.Fatalf("MintNonce(%q) = %v, want match", spelling, err)
		}
	}
	for _, bad := range []string{"https://evil.example", "http://shop.acme.example", "https://shop.acme.example:8443"} {
		if _, err := h.MintNonce(context.Background(), "reports", "u-1", bad, nil); err == nil {
			t.Fatalf("MintNonce(%q) succeeded, want rejection", bad)
		}
	}
}
