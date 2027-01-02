package queue

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
)

func (q *DBQueue) normalizeLegacyTimestamps(ctx context.Context) error {
	if q.dialect != dialectSQLite {
		return nil
	}
	layout := query.ProbeSQLiteBindLayout(ctx, q.db)
	specs := []struct {
		table, key string
		cols       []string
	}{
		{q.qt(), "id", []string{"created_at", "scheduled_at", "claimed_at"}},
		{q.schedulerSchedulesTable(), "id", []string{"next_run", "updated_at"}},
		{q.schedulerOccurrencesTable(), "occurrence_id", []string{"scheduled_tick", "created_at"}},
		{q.schedulerLeaseTable(), "name", []string{"expires_at", "heartbeat_at"}},
	}
	for _, s := range specs {
		if err := q.normalizeTimesFor(ctx, layout, s.table, s.key, s.cols...); err != nil {
			return err
		}
	}
	return nil
}

type legacyTimeRow struct {
	key  string
	vals []any
}

type queuePendingFix struct {
	key string
	fix query.TimeFix
}

func (q *DBQueue) normalizeTimesFor(ctx context.Context, layout, table, keyCol string, timeCols ...string) error {
	if !q.queueTableExists(ctx, table) {
		return nil
	}
	collected, err := q.readLegacyTimeRows(ctx, layout, table, keyCol, timeCols)
	if err != nil || len(collected) == 0 {
		return err
	}
	var all []queuePendingFix
	for _, r := range collected {
		cols := make([]query.StoredTime, len(timeCols))
		for i, name := range timeCols {
			cols[i] = query.StoredTime{Col: name, Raw: r.vals[i]}
		}
		fixes, err := query.SQLiteTimeFixes(layout, cols)
		if err != nil {
			return fmt.Errorf("queue: %w", err)
		}
		for _, f := range fixes {
			all = append(all, queuePendingFix{key: r.key, fix: f})
		}
	}
	return q.applyTimeFixesTx(ctx, table, keyCol, all)
}

func (q *DBQueue) applyTimeFixes(ctx context.Context, table, keyCol, key string, fixes []query.TimeFix) error {
	all := make([]queuePendingFix, len(fixes))
	for i, f := range fixes {
		all[i] = queuePendingFix{key: key, fix: f}
	}
	return q.applyTimeFixesTx(ctx, table, keyCol, all)
}

func (q *DBQueue) applyTimeFixesTx(ctx context.Context, table, keyCol string, all []queuePendingFix) error {
	if len(all) == 0 {
		return nil
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range all {
		stmt := fmt.Sprintf(`UPDATE %s SET %s=$1 WHERE %s=$2 AND CAST(%s AS TEXT)=$3`, table, p.fix.Col, keyCol, p.fix.Col)
		if _, err := tx.ExecContext(ctx, stmt, p.fix.At, p.key, p.fix.Read); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (q *DBQueue) readLegacyTimeRows(ctx context.Context, layout, table, keyCol string, timeCols []string) ([]legacyTimeRow, error) {
	selectCols := make([]string, 0, len(timeCols)+1)
	selectCols = append(selectCols, keyCol)
	for _, col := range timeCols {
		selectCols = append(selectCols, fmt.Sprintf("CAST(%s AS TEXT)", col))
	}
	where := query.SQLiteNonCanonicalTimePredicate(layout, timeCols...)
	rows, err := q.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s`, strings.Join(selectCols, ", "), table, where))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var collected []legacyTimeRow
	for rows.Next() {
		r := legacyTimeRow{vals: make([]any, len(timeCols))}
		dest := make([]any, 0, len(timeCols)+1)
		dest = append(dest, &r.key)
		for i := range r.vals {
			dest = append(dest, &r.vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		collected = append(collected, r)
	}
	return collected, rows.Err()
}

func (q *DBQueue) queueTableExists(ctx context.Context, quotedTable string) bool {
	var n int
	err := q.db.QueryRowContext(ctx, fmt.Sprintf("SELECT 1 FROM %s LIMIT 1", quotedTable)).Scan(&n)
	return err == nil || err == sql.ErrNoRows
}
