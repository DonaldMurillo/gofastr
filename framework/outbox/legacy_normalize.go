package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
)

func (o *Outbox) normalizeLegacyTimestamps(ctx context.Context) error {
	if o.dialect != dialectSQLite {
		return nil
	}
	layout := o.probeBindLayout(ctx)
	if err := o.normalizeParentTimes(ctx, layout); err != nil {
		return err
	}
	return o.normalizeDeliveryTimes(ctx, layout)
}

func (o *Outbox) probeBindLayout(ctx context.Context) string {
	return query.ProbeSQLiteBindLayout(ctx, o.db)
}

func timeText(col string) string {
	return fmt.Sprintf("CAST(%s AS TEXT) AS %s", col, col)
}

func (o *Outbox) parentTimeSelect() string {
	return fmt.Sprintf(`SELECT id, %s, %s, %s, %s FROM %s`,
		timeText("created_at"), timeText("dispatched_at"),
		timeText("next_attempt_at"), timeText("claimed_until"), o.qt())
}

type outboxPendingRow struct {
	key   []any
	fixes []query.TimeFix
}

func (o *Outbox) normalizeParentTimes(ctx context.Context, layout string) error {
	if !o.tableExists(ctx, o.table) {
		return nil
	}
	where := query.SQLiteNonCanonicalTimePredicate(layout, "created_at", "dispatched_at", "next_attempt_at", "claimed_until")
	rows, err := o.db.QueryContext(ctx, o.parentTimeSelect()+` WHERE `+where)
	if err != nil {
		return err
	}
	var pending []outboxPendingRow
	for rows.Next() {
		var id string
		var created, dispatched, next, claimed any
		if err := rows.Scan(&id, &created, &dispatched, &next, &claimed); err != nil {
			rows.Close()
			return err
		}
		fixes, err := query.SQLiteTimeFixes(layout, []query.StoredTime{
			{Col: "created_at", Raw: created},
			{Col: "dispatched_at", Raw: dispatched},
			{Col: "next_attempt_at", Raw: next},
			{Col: "claimed_until", Raw: claimed},
		})
		if err != nil {
			rows.Close()
			return fmt.Errorf("outbox: %w", err)
		}
		if len(fixes) > 0 {
			pending = append(pending, outboxPendingRow{key: []any{id}, fixes: fixes})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(pending) == 1 {
		return o.applyTimeFixes(ctx, o.qt(), []string{"id"}, pending[0].key, pending[0].fixes)
	}
	return o.applyTimeFixesTx(ctx, o.qt(), []string{"id"}, pending)
}

func (o *Outbox) normalizeDeliveryTimes(ctx context.Context, layout string) error {
	if !o.tableExists(ctx, o.deliveryTable) {
		return nil
	}
	where := query.SQLiteNonCanonicalTimePredicate(layout, "created_at", "next_attempt_at", "claimed_until", "dispatched_at")
	rows, err := o.db.QueryContext(ctx, fmt.Sprintf(
		`SELECT row_id, consumer, %s, %s, %s, %s FROM %s WHERE %s`,
		timeText("created_at"), timeText("next_attempt_at"),
		timeText("claimed_until"), timeText("dispatched_at"), o.qd(), where))
	if err != nil {
		return err
	}
	var pending []outboxPendingRow
	for rows.Next() {
		var rowID, consumer string
		var created, next, claimed, dispatched any
		if err := rows.Scan(&rowID, &consumer, &created, &next, &claimed, &dispatched); err != nil {
			rows.Close()
			return err
		}
		fixes, err := query.SQLiteTimeFixes(layout, []query.StoredTime{
			{Col: "created_at", Raw: created},
			{Col: "next_attempt_at", Raw: next},
			{Col: "claimed_until", Raw: claimed},
			{Col: "dispatched_at", Raw: dispatched},
		})
		if err != nil {
			rows.Close()
			return fmt.Errorf("outbox: %w", err)
		}
		if len(fixes) > 0 {
			pending = append(pending, outboxPendingRow{key: []any{rowID, consumer}, fixes: fixes})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(pending) == 1 {
		return o.applyTimeFixes(ctx, o.qd(), []string{"row_id", "consumer"}, pending[0].key, pending[0].fixes)
	}
	return o.applyTimeFixesTx(ctx, o.qd(), []string{"row_id", "consumer"}, pending)
}

func (o *Outbox) applyTimeFixes(ctx context.Context, table string, keyCols []string, keyVals []any, fixes []query.TimeFix) error {
	if len(fixes) == 0 {
		return nil
	}
	return o.applyTimeFixesTx(ctx, table, keyCols, []outboxPendingRow{{key: keyVals, fixes: fixes}})
}

func (o *Outbox) applyTimeFixesTx(ctx context.Context, table string, keyCols []string, pending []outboxPendingRow) error {
	if len(pending) == 0 {
		return nil
	}
	where := make([]string, len(keyCols))
	for i, col := range keyCols {
		where[i] = fmt.Sprintf("%s=$%d", col, i+2)
	}
	whereClause := strings.Join(where, " AND ")
	guard := len(keyCols) + 2
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range pending {
		for _, fix := range p.fixes {
			q := fmt.Sprintf(`UPDATE %s SET %s=$1 WHERE %s AND CAST(%s AS TEXT)=$%d`,
				table, fix.Col, whereClause, fix.Col, guard)
			args := append(append([]any{fix.At}, p.key...), fix.Read)
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (o *Outbox) tableExists(ctx context.Context, bareName string) bool {
	var n int
	q := fmt.Sprintf("SELECT 1 FROM %s LIMIT 1", query.QuoteFolded(bareName))
	err := o.db.QueryRowContext(ctx, q).Scan(&n)
	if err == nil || err == sql.ErrNoRows {
		return true
	}
	if !strings.Contains(strings.ToLower(err.Error()), "no such table") {
		slog.Default().Warn("outbox: table probe failed; skipping timestamp normalization this start",
			"table", bareName, "err", err)
	}
	return false
}
