package middleware

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNewSQLIdempotencyStore_TransientDialectProbeFailsClosed(t *testing.T) {
	t.Run("transient probe fails closed", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLIdempotencyStore(db)
			return err
		})
	})
	t.Run("pinned dialect skips probe", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("ALTER TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE INDEX IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		s, err := NewSQLIdempotencyStore(db, WithSQLIdempotencyDialect("postgres"))
		if err != nil || s == nil {
			t.Fatalf("NewSQLIdempotencyStore(pinned) = (%v, %v), want store", s, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}
