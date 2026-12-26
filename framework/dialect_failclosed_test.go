package framework

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestEnsureAuditTable_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		return EnsureAuditTable(db, "audit_log")
	})
}

func TestNewSQLBulkStore_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		_, err := newSQLBulkStore(ctx, db)
		return err
	})
}
