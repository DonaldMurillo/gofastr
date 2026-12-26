package queue

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNewDBQueue_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := NewDBQueue(db)
		return err
	})
}
