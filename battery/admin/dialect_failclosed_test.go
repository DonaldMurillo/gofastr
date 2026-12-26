package admin

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNewSavedViews_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		_, err := newSavedViews(ctx, db, "admin_saved_views")
		return err
	})
}
