package webhook

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNewSQLStores_TransientDialectProbeFailsClosed(t *testing.T) {
	t.Run("outbound store", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLStore(db, WithSQLAllowPlaintext())
			return err
		})
	})
	t.Run("inbound store", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLInboundStore(db)
			return err
		})
	})
}
