package embed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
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
