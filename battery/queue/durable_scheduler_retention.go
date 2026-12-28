package queue

import (
	"context"
	"fmt"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
)

const (
	defaultOccurrenceRetention  = 30 * 24 * time.Hour
	defaultRetentionSweepPeriod = time.Hour
)

func (s *DurableScheduler) sweepOccurrences(ctx context.Context, now time.Time) error {
	if s.occurrenceRetention <= 0 {
		return nil
	}
	s.retentionMu.Lock()
	defer s.retentionMu.Unlock()
	if !s.nextRetentionSweep.IsZero() && now.Before(s.nextRetentionSweep) {
		return nil
	}

	//gofastr:allow(iounderlock) only the scheduler's own evaluation loop (and a direct RunOnce) reach this sweep, once per tick; no request path or other worker waits on retentionMu, which exists to keep two RunOnce calls from sweeping at once
	_, err := s.queue.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s
		WHERE created_at < $1 AND (
			status='skipped'
			OR (
				status='enqueued'
				AND NOT EXISTS (
					SELECT 1 FROM %s j
					WHERE j.id=enqueued_job_id
					AND j.status <> 'done'
				)
			)
		)`, s.queue.schedulerOccurrencesTable(), s.queue.qt()),
		now.UTC().Add(-s.occurrenceRetention),
	)
	if err == nil {
		s.nextRetentionSweep = now.Add(defaultRetentionSweepPeriod)
	}
	return err
}

func (s *DurableScheduler) ensureHardeningSchema() error {
	table, it := s.queue.schedulerSchedulesTable(), s.queue.intType()
	cols := []struct{ name, def string }{
		{"version", "BIGINT NOT NULL DEFAULT 0"},
		{"lane", "TEXT NOT NULL DEFAULT ''"},
		{"priority", it + " NOT NULL DEFAULT 0"},
		{"max_attempts", it + " NOT NULL DEFAULT 0"},
		{"tz", "TEXT NOT NULL DEFAULT ''"},
		{"user_id", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, c := range cols {
		if err := s.queue.addTableColumn(table, c.name, c.def); err != nil {
			return err
		}
	}
	if err := s.queue.widenPostgresInts(table, "priority", "max_attempts"); err != nil {
		return err
	}
	occ := s.queue.schedulerOccurrencesTable()
	for _, stmt := range []string{
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (schedule_id, enqueued_job_id)", s.queue.indexOn("scheduler_occurrences_schedule_job_idx", occ)),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (created_at)", s.queue.indexOn("scheduler_occurrences_created_at_idx", occ)),
	} {
		if _, err := s.queue.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (q *DBQueue) indexOn(suffix, table string) string {
	name, err := query.SafeIdent(q.schedulerName("_" + suffix))
	if err != nil {
		panic(err)
	}
	return query.IndexOn(q.dialect == dialectSQLite, query.QuoteIndexName(name), table)
}
