package auth

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func TestRateLimitWindowParity(t *testing.T) {
	const block = 400 * time.Millisecond
	cfg := ratelimit.Config{MaxAttempts: 3, Window: time.Minute, BlockDuration: block, Scope: "parity"}
	sqlStore := func(open func(*testing.T) *sql.DB) func(*testing.T) ratelimit.Store {
		return func(t *testing.T) ratelimit.Store {
			s := NewSQLRateLimitStore(open(t), "parity_rate_limits")
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	sites := map[string]func(*testing.T) ratelimit.Store{
		"memory": func(*testing.T) ratelimit.Store { return nil },
		"sqlite": sqlStore(func(t *testing.T) *sql.DB {
			db, err := sql.Open("sqlite3", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = db.Close() })
			return db
		}),
		"postgres": sqlStore(func(t *testing.T) *sql.DB { return pgtest.DB(t) }),
	}
	want := []bool{true, true, true, false, false}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.Store = open(t)
			rl := ratelimit.NewLimiter(c)
			ctx := context.Background()
			run := func(phase string) {
				for i, w := range want {
					ok, retry, err := rl.Admit(ctx, "k")
					if err != nil || ok != w {
						t.Fatalf("%s attempt %d: allowed %v, %v; want %v", phase, i+1, ok, err, w)
					}
					if !ok && (retry <= 0 || retry > block) {
						t.Fatalf("%s attempt %d: retry after %v, want within the %v block", phase, i+1, retry, block)
					}
				}
			}
			run("first window")
			time.Sleep(block + 100*time.Millisecond)
			run("after the block")
			if ok, _, err := rl.Admit(ctx, "other"); !ok || err != nil {
				t.Fatalf("another key was refused: %v", err)
			}
		})
	}
}
