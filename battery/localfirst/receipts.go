package localfirst

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

const (
	receiptTable = "localfirst_applied"
	receiptLife  = 90 * 24 * time.Hour
)

// receipt is the mark the server leaves with a change it applies, so the same
// change sent again, after an answer that got lost, is not applied twice.
type receipt struct {
	user, copy string
	n          int64
}

// leave reports false when the change was applied before.
func (r receipt) leave(ctx context.Context, tx *sql.Tx) (first bool, err error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO `+receiptTable+` (user_id, copy_id, n, applied_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, copy_id, n) DO NOTHING`, r.user, r.copy, r.n, time.Now().Unix())
	if err != nil {
		return false, fmt.Errorf("note a change as applied: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// forgetAnswered deletes the receipts of changes the copy no longer sends: it
// sends every unanswered one first.
func (s *server) forgetAnswered(ctx context.Context, user string, req *syncRequest) error {
	_, err := s.app.DB.ExecContext(ctx, `DELETE FROM `+receiptTable+` WHERE user_id = $1 AND copy_id = $2 AND n < $3`, user, req.Copy, req.Ops[0].N)
	return err
}

// keepReceipts makes the table, and drops what browsers left behind long ago.
func (s *server) keepReceipts(ctx context.Context) error {
	dialect, err := migrate.DetectDialectStrictContext(ctx, s.app.DB)
	if err != nil {
		return err
	}
	datexport.Register(datexport.DataExporter{
		Name: receiptTable, Source: "localfirst", Table: receiptTable, PrimaryKey: "user_id,copy_id,n",
		Columns: []string{"user_id", "copy_id", "n", "applied_at"},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: receiptTable, Source: "localfirst", Table: receiptTable, Column: "user_id", Mode: datexport.EraseDelete,
	})
	return coremigrate.WithAdvisoryLock(ctx, s.app.DB, dialect, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+receiptTable+` (user_id TEXT NOT NULL, copy_id TEXT NOT NULL,
			n BIGINT NOT NULL, applied_at BIGINT NOT NULL, PRIMARY KEY (user_id, copy_id, n))`); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `DELETE FROM `+receiptTable+` WHERE applied_at < $1`, time.Now().Add(-receiptLife).Unix())
		return err
	})
}
