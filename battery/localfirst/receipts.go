package localfirst

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

const (
	receiptTable = "localfirst_applied"
	receiptLife  = 90 * 24 * time.Hour
	// lateLife is how long the first of two sends of a change can be on its way.
	lateLife = time.Hour
)

// receipt is the mark the server leaves with a change it applies. It tells the change by what
// it says too, for a browser that lost its last writes gives a number out again.
type receipt struct {
	user, copy string
	n          int64
	change     string
}

func receiptOf(user, copy string, o op) (receipt, error) {
	raw, err := json.Marshal(o)
	return receipt{user, copy, o.N, versionOf(raw)}, err
}

// leave reports false when the change was applied before.
func (r receipt) leave(ctx context.Context, tx *sql.Tx) (first bool, err error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO `+receiptTable+` (user_id, copy_id, n, change, applied_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, copy_id, n, change) DO NOTHING`, r.user, r.copy, r.n, r.change, time.Now().Unix())
	if err != nil {
		return false, fmt.Errorf("note a change as applied: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

var errOnlyAsking = errors.New("localfirst: only asking")

// applied reports whether the change r marks is saved, when its commit failed:
// the database may have made it all the same, or make it yet, and a second mark waits for that.
// It asks though nobody waits for the answer to ctx's request, for the change's callbacks do.
func (s *server) applied(ctx context.Context, r receipt) (made bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	err = s.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		first, err := r.leave(ctx, tx)
		made = !first
		return cmp.Or(err, errOnlyAsking)
	})
	if errors.Is(err, errOnlyAsking) {
		return made, nil
	}
	return false, err
}

// forgetAnswered deletes the receipts of changes the copy no longer sends, for
// it sends every unanswered one first, and those of the person's copies that
// did not come back.
func (s *server) forgetAnswered(ctx context.Context, user string, req *syncRequest) error {
	now := time.Now()
	_, err := s.app.DB.ExecContext(ctx, `DELETE FROM `+receiptTable+` WHERE user_id = $1
		AND (applied_at < $2 OR copy_id = $3 AND n < $4 AND applied_at < $5)`,
		user, now.Add(-receiptLife).Unix(), req.Copy, req.Ops[0].N, now.Add(-lateLife).Unix())
	return err
}

// keepReceipts makes the table, and drops what browsers left behind long ago.
func (s *server) keepReceipts(ctx context.Context) error {
	dialect, err := migrate.DetectDialectStrictContext(ctx, s.app.DB)
	if err != nil {
		return err
	}
	datexport.Register(datexport.DataExporter{
		Name: receiptTable, Source: "localfirst", Table: receiptTable, PrimaryKey: "user_id,copy_id,n,change",
		Columns: []string{"user_id", "copy_id", "n", "change", "applied_at"},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: receiptTable, Source: "localfirst", Table: receiptTable, Column: "user_id", Mode: datexport.EraseDelete,
	})
	return coremigrate.WithAdvisoryLock(ctx, s.app.DB, dialect, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+receiptTable+` (user_id TEXT NOT NULL, copy_id TEXT NOT NULL,
			n BIGINT NOT NULL, change TEXT NOT NULL, applied_at BIGINT NOT NULL, PRIMARY KEY (user_id, copy_id, n, change))`); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `DELETE FROM `+receiptTable+` WHERE applied_at < $1`, time.Now().Add(-receiptLife).Unix())
		return err
	})
}
