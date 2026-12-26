package outbox

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNew_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := New(db)
		return err
	})
}
