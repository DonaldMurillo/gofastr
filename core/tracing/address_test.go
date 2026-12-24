package tracing_test

import (
	"testing"

	_ "github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A scaffolded or generated app opens its database here and prints or logs
// whatever the first connection returns.
func TestOpenDBErrorHidesTheAddress(t *testing.T) {
	for _, dsn := range pgtest.UnreadableDSNs {
		db, err := tracing.OpenDB("postgres", dsn)
		if err == nil {
			err = db.Ping()
			_ = db.Close()
		}
		if err == nil {
			t.Fatalf("%s: connected", dsn)
		}
		pgtest.HidesUnreadableDSN(t, dsn, err.Error())
	}
}
