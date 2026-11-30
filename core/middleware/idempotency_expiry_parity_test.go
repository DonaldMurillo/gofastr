package middleware

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

type expiryParitySite struct {
	store     IdempotencyStore
	forceReap func()
	resident  func() int
}

func TestIdempotencyStoresExpireAlike(t *testing.T) {
	const ttl = 300 * time.Millisecond
	sites := map[string]func(t *testing.T) expiryParitySite{
		"memory": func(*testing.T) expiryParitySite {
			s := NewMemoryIdempotencyStore(ttl, WithMemoryIdempotencyInFlightTTL(ttl)).(*memoryIdempotencyStore)
			return expiryParitySite{s, func() { s.lastReap = time.Time{} }, func() int { return len(s.entries) }}
		},
		"sqlite": func(t *testing.T) expiryParitySite {
			db, _ := openSQLIdemStore(t)
			s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyTTL(ttl), WithSQLIdempotencyInFlightTTL(ttl))
			if err != nil {
				t.Fatal(err)
			}
			return sqlExpirySite(t, s)
		},
		"postgres": func(t *testing.T) expiryParitySite {
			s, err := NewSQLIdempotencyStore(pgtest.DB(t), WithSQLIdempotencyTTL(ttl), WithSQLIdempotencyInFlightTTL(ttl))
			if err != nil {
				t.Fatal(err)
			}
			return sqlExpirySite(t, s)
		},
	}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			site := open(t)
			s, ctx := site.store, context.Background()
			if _, ok, err := s.Begin(ctx, "done", "fp"); ok || err != nil {
				t.Fatalf("first claim: ok %v err %v", ok, err)
			}
			if err := s.Finish(ctx, "done", "fp", &IdempotentResponse{Status: 201, Body: []byte("x")}); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := s.Begin(ctx, "done", "fp"); !ok || err != nil {
				t.Fatalf("replay inside the TTL: ok %v err %v", ok, err)
			}
			if _, _, err := s.Begin(ctx, "claim", "fp"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.Begin(ctx, "claim", "fp"); !errors.Is(err, ErrInFlight) {
				t.Fatalf("second claim inside the in-flight TTL: %v, want ErrInFlight", err)
			}
			time.Sleep(ttl + 100*time.Millisecond)
			if _, ok, err := s.Begin(ctx, "claim", "fp"); ok || err != nil {
				t.Fatalf("claim past its in-flight TTL: ok %v err %v, want a fresh claim", ok, err)
			}
			site.forceReap()
			if _, _, err := s.Begin(ctx, "fresh", "fp"); err != nil {
				t.Fatal(err)
			}
			if n := site.resident(); n != 2 {
				t.Fatalf("%d entries resident after the reap, want 2 (the re-claim and the fresh claim)", n)
			}
			if _, ok, err := s.Begin(ctx, "done", "fp"); ok || err != nil {
				t.Fatalf("completed key past its TTL: ok %v err %v, want a fresh claim", ok, err)
			}
		})
	}
}

func sqlExpirySite(t *testing.T, s *SQLIdempotencyStore) expiryParitySite {
	return expiryParitySite{s, func() { s.lastReapUnix.Store(0) }, func() int {
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + s.table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}}
}
