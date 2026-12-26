package access

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestEnsureSchema_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		return NewGrantStore(db, NewRolePolicy()).EnsureSchema(ctx)
	})

	t.Run("cancelled context stops probe", func(t *testing.T) {
		db, _, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		store := NewGrantStore(db, NewRolePolicy())
		if err := store.EnsureSchema(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("EnsureSchema(canceled) = %v, want context.Canceled", err)
		}
	})
}
