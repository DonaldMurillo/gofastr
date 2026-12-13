package auth

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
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
			return sqltest.OpenMemory(t)
		}),
		"postgres": sqlStore(func(t *testing.T) *sql.DB { return pgtest.DB(t) }),
	}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.Store = open(t)
			rl := ratelimit.NewLimiter(c)
			admitWindow(t, rl, "first window", block, "k")
			time.Sleep(block + 100*time.Millisecond)
			admitWindow(t, rl, "after the block", block, "k")
			if ok, _, err := rl.Admit(context.Background(), "other"); !ok || err != nil {
				t.Fatalf("another key was refused: %v", err)
			}
			// A key the limiter folds is stored under its sha256, on both
			// sites alike: the window, the block and the clear after it hold
			// for the folded spelling an eraser names.
			for _, folded := range []string{
				strings.Repeat("long", 65), // 260 chars, over maxKeyLen
				"own\x00er",                // unstorable, folds too
			} {
				admitWindow(t, rl, "folded key", block, folded)
				time.Sleep(block + 100*time.Millisecond)
				admitWindow(t, rl, "folded key after the block", block, folded)
			}
		})
	}
}

// admitWindow runs one window of attempts on key "k": the first three
// pass, the next two are refused with a retry inside the block.
func admitWindow(t *testing.T, rl *ratelimit.Limiter, phase string, block time.Duration, key string) {
	t.Helper()
	for i, w := range []bool{true, true, true, false, false} {
		ok, retry, err := rl.Admit(context.Background(), key)
		if err != nil || ok != w {
			t.Fatalf("%s attempt %d: allowed %v, %v; want %v", phase, i+1, ok, err, w)
		}
		if !ok && (retry <= 0 || retry > block) {
			t.Fatalf("%s attempt %d: retry after %v, want within the %v block", phase, i+1, retry, block)
		}
	}
}
