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

func (q *DBQueue) normalizeTimesFor(ctx context.Context, layout, table, keyCol string, timeCols ...string) error {
	if !q.queueTableExists(ctx, table) {
		return nil
	}
	collected, err := q.readLegacyTimeRows(ctx, table, keyCol, timeCols)
	if err != nil {
		return err
	}
	for _, r := range collected {
		cols := make([]query.StoredTime, len(timeCols))
		for i, name := range timeCols {
			cols[i] = query.StoredTime{Col: name, Raw: r.vals[i]}
		}
		fixes, err := query.SQLiteTimeFixes(layout, cols)
		if err != nil {
			return fmt.Errorf("queue: %w", err)
		}
		if err := q.applyTimeFixes(ctx, table, keyCol, r.key, fixes); err != nil {
			return err
		}
	}
	return nil
}

func (q *DBQueue) readLegacyTimeRows(ctx context.Context, table, keyCol string, timeCols []string) ([]legacyTimeRow, error) {
	selectCols := make([]string, 0, len(timeCols)+1)
	selectCols = append(selectCols, keyCol)
	for _, col := range timeCols {
		selectCols = append(selectCols, fmt.Sprintf("CAST(%s AS TEXT)", col))
	}
	rows, err := q.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM %s`, strings.Join(selectCols, ", "), table))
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

func (q *DBQueue) applyTimeFixes(ctx context.Context, table, keyCol, key string, fixes []query.TimeFix) error {
	for _, f := range fixes {
		stmt := fmt.Sprintf(`UPDATE %s SET %s=$1 WHERE %s=$2 AND CAST(%s AS TEXT)=$3`, table, f.Col, keyCol, f.Col)
		if _, err := q.db.ExecContext(ctx, stmt, f.At, key, f.Read); err != nil {
			return err
		}
	}
	return nil
}

func (q *DBQueue) queueTableExists(ctx context.Context, quotedTable string) bool {
	var n int
	err := q.db.QueryRowContext(ctx, fmt.Sprintf("SELECT 1 FROM %s LIMIT 1", quotedTable)).Scan(&n)
	return err == nil || err == sql.ErrNoRows
}
