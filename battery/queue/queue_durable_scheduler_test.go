package queue

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func openDurableSchedulerDB(t *testing.T) *sql.DB {
	t.Helper()
	return openQueueFileDB(t, "scheduler.db", 5000, 8)
}

func newDurableTestQueue(t *testing.T, db *sql.DB) *DBQueue {
	t.Helper()
	return mustVal(NewDBQueue(db))(t)
}

func newDurableSched(t *testing.T, db *sql.DB, cfg DurableSchedulerConfig) (*DBQueue, *DurableScheduler) {
	t.Helper()
	q := newDurableTestQueue(t, db)
	return q, mustVal(NewDurableScheduler(q, cfg))(t)
}

func dstScheduler(t *testing.T, owner string) *DurableScheduler {
	t.Helper()
	_, s := newDurableSched(t, sqltest.OpenMemory(t), DurableSchedulerConfig{OwnerID: owner, LeaseDuration: time.Minute})
	return s
}

func newTZScheduler(t *testing.T, owner string) *DurableScheduler { return dstScheduler(t, owner) }

func pendingJobs(t *testing.T, q *DBQueue) []Job {
	t.Helper()
	return mustVal(q.ListJobs(context.Background(), "pending", 100, 0))(t)
}

func occurrenceStatuses(t *testing.T, q *DBQueue) map[string]int {
	t.Helper()
	rows := mustVal(q.db.Query("SELECT status, COUNT(*) FROM " + q.schedulerOccurrencesTable() + " GROUP BY status"))(t)
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		must(t, rows.Scan(&status, &count))
		got[status] = count
	}
	must(t, rows.Err())
	return got
}

func drainPending(t *testing.T, q *DBQueue) {
	t.Helper()
	for {
		job, err := q.Dequeue(context.Background(), "job")
		if err != nil {
			return
		}
		must(t, q.Ack(context.Background(), job))
	}
}

func scanForColumn(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows := mustVal(db.Query("PRAGMA table_info(" + table + ")"))(t)
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt any
		must(t, rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
		if name == column {
			return true
		}
	}
	must(t, rows.Err())
	return false
}

func utc(year, month, day, hour, min int) time.Time {
	return time.Date(year, time.Month(month), day, hour, min, 0, 0, time.UTC)
}

func insertOccurrenceRow(t *testing.T, db *sql.DB, q *DBQueue, id, schedID, status, skipReason, owner, jobID string, tick, created time.Time) {
	t.Helper()
	must(t, err2(db.Exec(fmt.Sprintf(`INSERT INTO %s
		(occurrence_id, schedule_id, scheduled_tick, status, skip_reason, claim_owner, claim_fence, created_at, enqueued_job_id)
		VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8)`, q.schedulerOccurrencesTable()),
		id, schedID, tick, status, skipReason, owner, created, jobID)))
}

func assertOccurrenceCount(t *testing.T, db *sql.DB, q *DBQueue, id string, want int) {
	t.Helper()
	var count int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerOccurrencesTable()+" WHERE occurrence_id=$1", id).Scan(&count))
	wantEq(t, count, want, "occurrence "+id)
}

func TestPG_TinyIntervalSkipsNotWedges(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "tiny", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("a-tiny", time.Second).Job("tiny", nil).RegisterAt(base.Add(-time.Second)))
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, err2(db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET interval_ns=1 WHERE id=$1", "a-tiny")))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
	var digest int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.qt()+" WHERE type=$1", "digest").Scan(&digest))
	wantEq(t, digest, 1)
}

func TestDurableIntervalFloor(t *testing.T) {
	s := dstScheduler(t, "floor")
	for _, d := range []time.Duration{time.Nanosecond, time.Microsecond, time.Millisecond - 1} {
		checkTrue(t, s.Every("tiny", d).Job("tiny", nil).Register() != nil, "Every(%s) registered", d)
	}
	must(t, s.Every("ok", time.Millisecond).Job("ok", nil).Register())
}

func TestDurableSchedulerHardeningDefaults(t *testing.T) {
	_, s := newDurableSched(t, sqltest.OpenMemory(t), DurableSchedulerConfig{})
	wantEq(t, s.occurrenceRetention, 30*24*time.Hour)
	wantEq(t, s.maxCatchUpOccurrences, 1000)
}

func TestCronFallBackFiresOnce(t *testing.T) {
	s := dstScheduler(t, "fallback")
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("night", "30 1 * * *").Job("job", nil).RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 5, 30)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
	drainPending(t, s.queue)
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 6, 30)))
	wantEq(t, len(pendingJobs(t, s.queue)), 0)
}

func assertNYCronFiresOnce(t *testing.T, s *DurableScheduler, name string, regAt, runAt time.Time) {
	t.Helper()
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron(name, "0 2 * * *").Job("job", nil).RegisterAt(regAt.In(loc)))
	must(t, s.RunOnce(context.Background(), runAt.In(loc)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestCronSpringForwardFiresAtTransition(t *testing.T) {
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	assertNYCronFiresOnce(t, dstScheduler(t, "springfwd"), "early",
		time.Date(2026, 3, 7, 12, 0, 0, 0, loc), time.Date(2026, 3, 8, 8, 0, 0, 0, loc))
}

func wantFallBackSteps(t *testing.T, zone, spec string, base time.Time, want []int, steps ...time.Time) {
	t.Helper()
	s := dstScheduler(t, "fallback-steps")
	loc := mustVal(time.LoadLocation(zone))(t)
	must(t, s.Cron("night", spec).Job("job", nil).RegisterAt(base.In(loc)))
	counts := make([]int, 0, len(steps))
	for _, at := range steps {
		must(t, s.RunOnce(context.Background(), at))
		counts = append(counts, len(pendingJobs(t, s.queue)))
		drainPending(t, s.queue)
	}
	wantTrue(t, slices.Equal(counts, want), "counts=%v want=%v", counts, want)
}

func TestCronFallBackStepwiseScenarios(t *testing.T) {
	for _, sc := range []struct {
		name, zone, spec string
		base             time.Time
		want             []int
		steps            []time.Time
	}{
		{"two firing minutes in the repeated hour", "America/New_York", "0,30 1 * * *", utc(2026, 10, 31, 16, 0),
			[]int{1, 1, 0, 0, 1}, []time.Time{utc(2026, 11, 1, 5, 0), utc(2026, 11, 1, 5, 30), utc(2026, 11, 1, 6, 0), utc(2026, 11, 1, 6, 30), utc(2026, 11, 2, 6, 0)}},
		{"half-hour shift (Lord Howe)", "Australia/Lord_Howe", "0,30,45 1,2 * * *", utc(2026, 4, 4, 14, 10),
			[]int{1, 1, 0, 0, 1}, []time.Time{utc(2026, 4, 4, 14, 30), utc(2026, 4, 4, 14, 45), utc(2026, 4, 4, 15, 0), utc(2026, 4, 4, 15, 15), utc(2026, 4, 4, 15, 30)}},
	} {
		t.Run(sc.name, func(t *testing.T) { wantFallBackSteps(t, sc.zone, sc.spec, sc.base, sc.want, sc.steps...) })
	}
}

func TestCronFallBackTwoMinutesCatchUp(t *testing.T) {
	s := dstScheduler(t, "fallback-catchup")
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("night", "0,30 1 * * *").Job("job", nil).RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 8, 0)))
	got := occurrenceStatuses(t, s.queue)
	wantTrue(t, got["enqueued"] == 1 && got["skipped"] == 1 && len(got) == 2, "occurrences=%v", got)
}

func TestCronSpringForwardHalfHourShift(t *testing.T) {
	wantFallBackSteps(t, "Australia/Lord_Howe", "15 2 * * *", utc(2026, 10, 3, 0, 0), []int{1, 0},
		utc(2026, 10, 3, 15, 30), utc(2026, 10, 3, 16, 0))
}

func TestDurableSchedulerEraserOrder(t *testing.T) {
	q, _ := newDurableSched(t, openDurableSchedulerDB(t), DurableSchedulerConfig{})
	pos := map[string]int{}
	for i, e := range datexport.AllErasers() {
		pos[e.Name] = i + 1
	}
	jobs := pos[datexport.ScopedName("queue_jobs", q.table)]
	schedules := pos[datexport.ScopedName("queue_scheduler_schedules", q.schedulerName("_scheduler_schedules"))]
	sweep := pos[datexport.ScopedName(schedulerJobSweepEraser, q.table)]
	wantTrue(t, jobs > 0 && schedules > 0 && sweep > schedules, "jobs=%d schedules=%d sweep=%d", jobs, schedules, sweep)
}

func waitPGLockWaiters(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	for range 400 {
		var c int
		must(t, db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND datname=current_database()`).Scan(&c))
		if c >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("never saw %d lock waiters", n)
}

func TestDurableSchedulerEraseRacingATick(t *testing.T) {
	ctx, db := context.Background(), pgtest.DB(t)
	db.SetMaxOpenConns(8)
	q := mustVal(NewDBQueue(db, WithWorkers(0)))(t)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	must(t, s.Every("digest-u1", time.Minute).Job("digest", json.RawMessage(`{"email":"u1@example.com"}`)).UserID("u1").RegisterAt(base))
	now := base.Add(time.Minute)
	blocker := mustVal(db.BeginTx(ctx, nil))(t)
	defer blocker.Rollback()
	must(t, err2(blocker.Exec(`INSERT INTO queue_jobs (id, type, created_at, scheduled_at) VALUES ($1,'x',now(),now())`, stableOccurrenceID("digest-u1", now))))
	schedDone, eraseDone := make(chan error, 1), make(chan error, 1)
	go func() { schedDone <- s.RunOnce(ctx, now) }()
	waitPGLockWaiters(t, db, 1)
	go func() { _, err := framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"); eraseDone <- err }()
	waitPGLockWaiters(t, db, 2)
	must(t, blocker.Rollback())
	must(t, <-schedDone)
	must(t, <-eraseDone)
	wantEq(t, countJobs(t, db, q.qt()), 0)
}

func TestFixedZoneFirstRunIsNotSkipped(t *testing.T) {
	s := newTZScheduler(t, "fixed")
	base := time.Date(2026, 1, 1, 3, 0, 0, 0, time.FixedZone("UTC-05", -5*3600))
	must(t, s.Cron("daily-fixed", "0 2 * * *").Job("job", nil).RegisterAt(base))
	for _, tick := range []time.Time{utc(2026, 1, 2, 2, 0), utc(2026, 1, 2, 7, 0)} {
		must(t, s.RunOnce(context.Background(), tick))
	}
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestDurableSchedulerWatermarkCASUsesVersionNotTimestamps(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	base := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", base.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	var version int64
	must(t, db.QueryRow("SELECT version FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&version))
	wantEq(t, version, int64(1))
}

func TestDurableSchedulerHookPanicLogsAndCommits(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "hook-panic", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s.beforeOccurrenceCommit = func() { panic("hook boom") }
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	wantEq(t, occurrenceStatuses(t, q)["enqueued"], 1)
	wantContains(t, buf.String(), "hook boom")
}

func TestDurableSchedulerMigratesExistingSchedulesTableVersion(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(fmt.Sprintf(`CREATE TABLE %s (id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL, interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '', next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`, q.schedulerSchedulesTable()))))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	wantTrue(t, scanForColumn(t, db, q.schedulerSchedulesTable(), "version"), "missing version column")
}

func TestDurableSchedulerRetentionPrunesOnlySafeOldOccurrences(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute, OccurrenceRetention: 24 * time.Hour})
	ctx, now := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, q.Enqueue(ctx, Job{ID: "done-job", Type: "test"}))
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.ID, "done-job")
	must(t, q.Ack(ctx, claimed))
	must(t, q.Enqueue(ctx, Job{ID: "live-job", Type: "test"}))
	old, recent := now.Add(-48*time.Hour), now.Add(-time.Hour)
	insertOccurrenceRow(t, db, q, "old-skipped", "digest", "skipped", "", "replica-a", "", old, old)
	insertOccurrenceRow(t, db, q, "old-live", "digest", "enqueued", "", "replica-a", "live-job", old.Add(time.Minute), old)
	insertOccurrenceRow(t, db, q, "old-done", "digest", "enqueued", "", "replica-a", "done-job", old.Add(2*time.Minute), old)
	insertOccurrenceRow(t, db, q, "recent-skipped", "digest", "skipped", "", "replica-a", "", recent, recent)
	must(t, s.RunOnce(ctx, now))
	got := sqltest.Column(t, db, "SELECT occurrence_id FROM "+q.schedulerOccurrencesTable()+" ORDER BY occurrence_id")
	wantTrue(t, slices.Equal(got, []string{"old-live", "recent-skipped"}), "retained=%v", got)
}

func TestDurableSchedulerCreatesScheduleJobIndex(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, _ := newDurableSched(t, db, DurableSchedulerConfig{})
	var sqlText string
	must(t, db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name=$1`, q.table+"_scheduler_occurrences_schedule_job_idx").Scan(&sqlText))
}

func TestDurableSchedulerBoundsCatchUp(t *testing.T) {
	const limit = 8
	base, now := utc(2020, 1, 1, 0, 0), utc(2020, 1, 1, 0, 0).Add(6*365*24*time.Hour)
	for _, tc := range []struct {
		name  string
		build func(*DurableScheduler) *DurableScheduleBuilder
	}{
		{"interval", func(s *DurableScheduler) *DurableScheduleBuilder { return s.Every("bounded", time.Millisecond) }},
		{"cron", func(s *DurableScheduler) *DurableScheduleBuilder { return s.Cron("bounded", "* * * * *") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sqltest.OpenMemory(t)
			q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "bounded", LeaseDuration: time.Minute, MaxCatchUpOccurrences: limit})
			must(t, tc.build(s).Job("bounded", nil).RegisterAt(base))
			must(t, s.RunOnce(context.Background(), now))
			var occ int
			must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerOccurrencesTable()).Scan(&occ))
			wantEq(t, occ, limit)
			var raw any
			must(t, db.QueryRow("SELECT MAX(scheduled_tick) FROM "+q.schedulerOccurrencesTable()).Scan(&raw))
			newest := mustVal(query.ParseDBTime(raw))(t)
			wantTrue(t, now.Sub(newest) <= time.Minute, "newest=%v", newest)
		})
	}
}

func TestOccurrenceRetentionDisableAndCadence(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "retention", OccurrenceRetention: 24 * time.Hour})
	ctx, now := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.sweepOccurrences(ctx, now))
	insertOccurrenceRow(t, db, q, "after-sweep", "bounded", "skipped", "missed", "retention", "", now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	must(t, s.sweepOccurrences(ctx, now.Add(time.Minute)))
	assertOccurrenceCount(t, db, q, "after-sweep", 1)
	must(t, s.sweepOccurrences(ctx, now.Add(time.Hour)))
	assertOccurrenceCount(t, db, q, "after-sweep", 0)
	disabled := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "disabled", OccurrenceRetention: -1}))(t)
	insertOccurrenceRow(t, db, q, "disabled", "bounded", "skipped", "missed", "retention", "", now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	must(t, disabled.sweepOccurrences(ctx, now.Add(24*time.Hour)))
	assertOccurrenceCount(t, db, q, "disabled", 1)
}

func TestPG_SchedulerLongTableName(t *testing.T) {
	for _, n := range []int{45, 63} {
		t.Run(fmt.Sprintf("len%d", n), func(t *testing.T) {
			db := pgtest.DB(t)
			q := mustVal(NewDBQueue(db, WithTable(strings.Repeat("q", n))))(t)
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "long", LeaseDuration: time.Minute}))(t)
			base := utc(2026, 7, 18, 12, 0)
			must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
			must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
			wantEq(t, len(pendingJobs(t, q)), 1)
			var tables, indexes int
			must(t, db.QueryRow(`SELECT COUNT(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename LIKE 'qqq%'`).Scan(&tables))
			wantEq(t, tables, 4)
			must(t, db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = $1`, q.schedulerName("_scheduler_occurrences")).Scan(&indexes))
			wantEq(t, indexes, 4)
		})
	}
}

func TestSchedulerNamesOnPostgres(t *testing.T) {
	names := func(n int) (string, []string) {
		q := &DBQueue{table: strings.Repeat("q", n), dialect: dialectPostgres}
		out := make([]string, len(schedulerSuffixes))
		for i, s := range schedulerSuffixes {
			out[i] = q.schedulerName(s)
		}
		return q.table, out
	}
	table, got := names(30)
	for i, s := range schedulerSuffixes {
		checkEq(t, got[i], pgCut(table+s), s)
	}
	table, got = names(45)
	for i, s := range schedulerSuffixes[:3] {
		checkEq(t, got[i], pgCut(table+s), s)
	}
	for i, s := range schedulerSuffixes[3:] {
		checkTrue(t, got[3+i] != pgCut(table+s), "index %s collided", s)
	}
	for n := 1; n <= 80; n++ {
		table, got := names(n)
		seen := map[string]bool{pgCut(table): true}
		for i, name := range got {
			checkTrue(t, len(name) <= maxIdentLen && !seen[name], "len=%d %s=%q", n, schedulerSuffixes[i], name)
			seen[name] = true
		}
	}
	q := &DBQueue{table: strings.Repeat("q", 63), dialect: dialectSQLite}
	checkEq(t, q.schedulerName("_scheduler_leases"), q.table+"_scheduler_leases")
}

func TestDurableSchedulerSkipsTickWhilePriorOccurrenceIsActive(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 5 * time.Minute})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	first := pendingJobs(t, q)
	wantEq(t, len(first), 1)
	must(t, s.RunOnce(ctx, base.Add(2*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	var reason string
	must(t, db.QueryRow("SELECT skip_reason FROM "+q.schedulerOccurrencesTable()+" WHERE schedule_id=$1 AND status='skipped'", "digest").Scan(&reason))
	wantEq(t, reason, "overlap")
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.OccurrenceID, first[0].OccurrenceID)
	must(t, q.Ack(ctx, claimed))
	must(t, s.RunOnce(ctx, base.Add(3*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestPG_CommitNeedsTheSameFenceAndAnUnexpiredLease(t *testing.T) {
	assertCommitRechecksLease(t, pgtest.DB)
}

func TestPG_DurableSchedulerVersionCASIgnoresTimestampRoundTrip(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "postgres-a", LeaseDuration: time.Minute})
	base := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", base.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestPG_CronNonUTCTick(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "postgres-tz", LeaseDuration: time.Minute})
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("daily-local", "0 2 * * *").Job("job", nil).RegisterAt(time.Date(2026, 1, 15, 1, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), time.Date(2026, 1, 15, 2, 0, 0, 0, loc).Add(time.Microsecond)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestReplayedJobStillBlocksOverlap(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 5 * time.Minute, OccurrenceRetention: time.Hour})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).MaxAttempts(1).RegisterAt(base))
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	job := mustVal(q.Dequeue(ctx, "digest"))(t)
	must(t, q.Nack(ctx, job))
	later := base.Add(3 * time.Hour)
	must(t, s.sweepOccurrences(ctx, later))
	must(t, q.Replay(ctx, job.ID))
	must(t, s.RunOnce(ctx, later))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestDurableSchedulerReregisterFencesStaleDefinition(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "sqlite-owner", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("old-definition", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		s.beforeOccurrenceCommit = nil
		must(t, s.Every("digest", time.Minute).Job("new-definition", nil).RegisterAt(base))
	}
	due := base.Add(time.Minute)
	must(t, s.RunOnce(context.Background(), due))
	wantEq(t, len(pendingJobs(t, q)), 0)
	must(t, s.RunOnce(context.Background(), due))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].Type == "new-definition", "jobs=%+v", jobs)
}

func TestLeaseSkewStillFencesOldOwner(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, sA := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "skew-lagged", LeaseDuration: 30 * time.Second})
	_, sB := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "skew-ahead", LeaseDuration: 30 * time.Second})
	base := utc(2026, 8, 30, 9, 0)
	must(t, sA.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	paused, resume, firstDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	sA.beforeOccurrenceCommit = func() { close(paused); <-resume }
	go func() { firstDone <- sA.RunOnce(context.Background(), base.Add(time.Minute)) }()
	<-paused
	must(t, sB.RunOnce(context.Background(), base.Add(time.Minute+65*time.Second)))
	close(resume)
	must(t, <-firstDone)
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
	var owner string
	var fence int64
	must(t, db.QueryRow("SELECT owner_id, fence FROM "+q1.schedulerLeaseTable()+" WHERE name=$1", durableSchedulerLeaseName).Scan(&owner, &fence))
	wantTrue(t, owner == "skew-ahead" && fence == 2, "lease=%s/%d", owner, fence)
	must(t, sA.RunOnce(context.Background(), base.Add(time.Minute+5*time.Second)))
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestLeaseStealFencesWithoutVersionBump(t *testing.T) {
	assertLeaseStealFencesAlone(t, openDurableSchedulerDB(t))
}

func TestCommitNeedsTheSameFenceAndAnUnexpiredLease(t *testing.T) {
	assertCommitRechecksLease(t, openDurableSchedulerDB)
}

func assertCommitRechecksLease(t *testing.T, open func(*testing.T) *sql.DB) {
	t.Helper()
	base := utc(2026, 8, 30, 9, 0)
	for name, change := range map[string]string{"fence": "SET fence=fence+1", "expired": "SET expires_at=$1"} {
		t.Run(name, func(t *testing.T) {
			q, s := newDurableSched(t, open(t), DurableSchedulerConfig{OwnerID: "recheck", LeaseDuration: 30 * time.Second})
			must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
			moved := false
			s.beforeOccurrenceCommit = func() {
				var args []any
				if name == "expired" {
					args = append(args, base)
				}
				must(t, err2(q.db.Exec("UPDATE "+q.schedulerLeaseTable()+" "+change, args...)))
				moved = true
			}
			must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
			wantTrue(t, moved, "seam never ran")
			checkEq(t, len(pendingJobs(t, q)), 0)
			checkEq(t, len(occurrenceStatuses(t, q)), 0)
		})
	}
}

func assertLeaseStealFencesAlone(t *testing.T, db *sql.DB) {
	t.Helper()
	q1, sA := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "steal-a", LeaseDuration: 30 * time.Second})
	_, sB := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "steal-b", LeaseDuration: 30 * time.Second})
	base := utc(2026, 8, 30, 9, 0)
	must(t, sA.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	stolen := false
	sA.beforeOccurrenceCommit = func() {
		_, owned, err := sB.acquireLease(context.Background(), base.Add(time.Minute+65*time.Second))
		wantTrue(t, err == nil && owned, "takeover=%v err=%v", owned, err)
		stolen = true
	}
	must(t, sA.RunOnce(context.Background(), base.Add(time.Minute)))
	wantTrue(t, stolen, "seam never ran")
	wantEq(t, len(pendingJobs(t, q1)), 0)
	wantEq(t, len(occurrenceStatuses(t, q1)), 0)
}

func seedHealthyAndPoisonSchedules(t *testing.T, db *sql.DB, q *DBQueue, s *DurableScheduler, now time.Time) {
	t.Helper()
	base := now.Add(-2 * time.Hour)
	must(t, s.Every("healthy", time.Hour).Job("healthy.job", nil).RegisterAt(base))
	must(t, s.Every("poison", time.Hour).Job("poison.job", nil).RegisterAt(base))
	must(t, err2(db.Exec(fmt.Sprintf("UPDATE %s SET next_run = '0000-00-00 00:00:00' WHERE id = 'poison'", q.schedulerSchedulesTable()))))
}

func TestCorruptRowDoesNotStopSchedules(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{})
	now := time.Now().UTC().Truncate(time.Second)
	seedHealthyAndPoisonSchedules(t, db, q, s, now)
	must(t, s.RunOnce(context.Background(), now))
	var fired int
	must(t, db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE type = 'healthy.job'", q.qt())).Scan(&fired))
	wantEq(t, fired, 1)
}

func TestStartSurvivesPoisonRowAndKeepsFiring(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{LeaseDuration: 300 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seedHealthyAndPoisonSchedules(t, db, q, s, time.Now().UTC().Truncate(time.Second))
	startErr := make(chan error, 1)
	go func() { startErr <- s.Start(ctx) }()
	waitFor(t, func() bool {
		select {
		case err := <-startErr:
			t.Fatalf("Start exited: %v", err)
		default:
		}
		var n int
		must(t, db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE type = 'healthy.job'", q.qt())).Scan(&n))
		return n >= 1
	}, 5*time.Second, "healthy schedule fired")
	select {
	case err := <-startErr:
		t.Fatalf("Start exited after heartbeat: %v", err)
	case <-time.After(time.Second):
	}
	cancel()
}

func seedSkippedSpinDB(t *testing.T, db *sql.DB, owner string, base time.Time) (*DBQueue, *DurableScheduler) {
	t.Helper()
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: owner, LeaseDuration: 30 * time.Second})
	must(t, s.Every("broken", time.Second).Job("broken", nil).RegisterAt(base.Add(-time.Second)))
	must(t, s.Every("healthy", time.Minute).Job("healthy", nil).RegisterAt(base))
	must(t, err2(db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET interval_ns=1 WHERE id=$1", "broken")))
	return q, s
}

func TestSkippedScheduleDoesNotSpinStart(t *testing.T) {
	forBackendDBs(t, func(t *testing.T, db *sql.DB) {
		ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
		_, s := seedSkippedSpinDB(t, db, "spin", base)
		now, heartbeat := base.Add(30*time.Second), 10*time.Second
		must(t, s.RunOnce(ctx, now))
		checkEq(t, mustVal(s.nextWakeDelay(ctx, now, heartbeat))(t), heartbeat)
		checkEq(t, mustVal(s.nextWakeDelay(ctx, base.Add(55*time.Second), heartbeat))(t), 5*time.Second)
	})
}

func TestSkippedScheduleStartLoopWaitsHeartbeat(t *testing.T) {
	forBackendDBs(t, func(t *testing.T, db *sql.DB) {
		base := utc(2026, 7, 18, 12, 0)
		q, s := seedSkippedSpinDB(t, db, "spin-loop", base)
		q.now = func() time.Time { return base.Add(30 * time.Second) }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first, done := make(chan time.Duration, 1), make(chan error, 1)
		s.passDone = func(_ time.Time, delay time.Duration) {
			select {
			case first <- delay:
			default:
			}
			cancel()
		}
		go func() { done <- s.Start(ctx) }()
		delay := <-first
		must(t, <-done)
		checkEq(t, delay, 10*time.Second)
	})
}

func TestDurableSchedulerSQLiteVersionAndRetention(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "sqlite-owner", LeaseDuration: time.Minute, OccurrenceRetention: 24 * time.Hour})
	now := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", map[string]any{"tenant": "one"}).RegisterAt(now))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", now.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), now.Add(time.Minute)))
	var version, jobs int
	must(t, db.QueryRow("SELECT version FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&version))
	wantEq(t, version, 1)
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.qt()).Scan(&jobs))
	wantEq(t, jobs, 1)
	old := now.Add(-48 * time.Hour)
	insertOccurrenceRow(t, db, q, "old-skipped", "digest", "skipped", "catch-up-cap", "sqlite-owner", "", old, old)
	must(t, s.RunOnce(context.Background(), now.Add(time.Minute+defaultRetentionSweepPeriod)))
	assertOccurrenceCount(t, db, q, "old-skipped", 0)
}

func TestScheduleRejectsBadPayload(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload any
	}{
		{"unsupported", make(chan string)},
		{"raw", json.RawMessage(`{"broken":`)},
		{"bytes", []byte(`{"broken":`)},
		{"string", `{"broken":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "bad-payload"})
			wantTrue(t, s.Every("bad-payload", time.Minute).Job("email", tc.payload).RegisterAt(utc(2026, 7, 28, 12, 0)) != nil, "accepted invalid payload")
			var count int
			must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerSchedulesTable()).Scan(&count))
			wantEq(t, count, 0)
		})
	}
}

func TestScheduleStoresNilAsNull(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "nil-payload"})
	must(t, s.Every("nil-payload", time.Minute).Job("email", nil).RegisterAt(utc(2026, 7, 28, 12, 0)))
	var payload string
	must(t, db.QueryRow("SELECT payload FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "nil-payload").Scan(&payload))
	wantEq(t, payload, "null")
}

func TestDurableSchedulerReplicasEnqueueOneOccurrence(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, s1 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	_, s2 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-b", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s1.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, s := range []*DurableScheduler{s1, s2} {
		wg.Go(func() { errs <- s.RunOnce(context.Background(), base.Add(time.Minute)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		checkEq(t, err, nil)
	}
	jobs := pendingJobs(t, q1)
	wantTrue(t, len(jobs) == 1 && jobs[0].OccurrenceID != "", "jobs=%+v", jobs)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestDurableSchedulerFencesPausedClaimantAfterLeaseHandoff(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, s1 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 30 * time.Second})
	_, s2 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-b", LeaseDuration: 30 * time.Second})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s1.Every("retention", time.Minute).Job("retain", nil).RegisterAt(base))
	paused, resume, firstDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	s1.beforeOccurrenceCommit = func() { close(paused); <-resume }
	go func() { firstDone <- s1.RunOnce(context.Background(), base.Add(time.Minute)) }()
	<-paused
	must(t, s2.RunOnce(context.Background(), base.Add(91*time.Second)))
	close(resume)
	must(t, <-firstDone)
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestDurableSchedulerRestartResumesPersistedWatermark(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, first := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "before-restart", LeaseDuration: 10 * time.Second})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, first.Every("backup", time.Minute).Job("backup", nil).RegisterAt(base))
	must(t, first.RunOnce(ctx, base.Add(time.Minute)))
	firstJobs := pendingJobs(t, q)
	wantEq(t, len(firstJobs), 1)
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.OccurrenceID, firstJobs[0].OccurrenceID)
	must(t, q.Ack(ctx, claimed))
	restarted := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "after-restart", LeaseDuration: 10 * time.Second}))(t)
	must(t, restarted.Every("backup", time.Minute).Job("backup", nil).RegisterAt(base))
	must(t, restarted.RunOnce(ctx, base.Add(2*time.Minute)))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].OccurrenceID != firstJobs[0].OccurrenceID, "jobs=%+v", jobs)
}

func TestDurableSchedulerRecordsMissedTicksInsteadOfBursting(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(3*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	st := occurrenceStatuses(t, q)
	wantTrue(t, st["skipped"] == 2 && st["enqueued"] == 1, "statuses=%v", st)
}

func TestDurableSchedulerMigratesExistingSchedulesTableTZ(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE `+q.schedulerSchedulesTable()+` (id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL, interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '', next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`)))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	wantTrue(t, scanForColumn(t, db, q.schedulerSchedulesTable(), "tz"), "missing tz column")
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
}

func TestDurableSchedulerFreshSchemaHasTZColumn(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, _ := newDurableSched(t, db, DurableSchedulerConfig{})
	var found bool
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='tz'", strings.Trim(q.schedulerSchedulesTable(), `"`)).Scan(&found); err != nil && !errors.Is(err, sql.ErrNoRows) {
		found = scanForColumn(t, db, q.schedulerSchedulesTable(), "tz")
	}
	wantTrue(t, found, "fresh schema missing tz column")
}

func TestDurableSchedulerPersistsTZOnRegistration(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, first := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "first", LeaseDuration: time.Minute})
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, first.Cron("daily-local", "0 2 * * *").Job("digest", nil).RegisterAt(time.Date(2026, 1, 15, 1, 0, 0, 0, loc)))
	var tz string
	must(t, db.QueryRow("SELECT tz FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "daily-local").Scan(&tz))
	wantEq(t, tz, "America/New_York")
}

func TestDurableSchedulerPoisonedScheduleDoesNotKillOthers(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "isolated", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("healthy", time.Minute).Job("healthy", nil).RegisterAt(base))
	must(t, err2(db.Exec("INSERT INTO "+q.schedulerSchedulesTable()+" (id, job_type, payload, interval_ns, cron_spec, tz, lane, priority, max_attempts, next_run, updated_at, version) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)",
		"poison", "poison-job", "null", 0, "not a cron", "", "", 0, 0, base.Add(time.Minute), base, 0)))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].Type == "healthy", "jobs=%+v", jobs)
}

func TestDurableSchedulerTZNameHelper(t *testing.T) {
	ny := mustVal(time.LoadLocation("America/New_York"))(t)
	wantEq(t, tzName(time.UTC), "")
	wantEq(t, tzName(nil), "")
	wantEq(t, tzName(time.FixedZone("UTC-05", -5*3600)), "")
	wantEq(t, tzName(ny), "America/New_York")
}

func TestDurableSchedulerLocationHelper(t *testing.T) {
	ny := mustVal(time.LoadLocation("America/New_York"))(t)
	wantEq(t, (&durableSchedule{}).location(), time.UTC)
	wantEq(t, (&durableSchedule{tz: "not-a-real-zone"}).location(), time.UTC)
	wantEq(t, (&durableSchedule{tz: "America/New_York"}).location().String(), ny.String())
}

func TestBoundedDueTicksCadenceChangeRecovery(t *testing.T) {
	base := utc(2026, 1, 15, 0, 0)
	sch := durableSchedule{id: "switch", cronSpec: "0 2 * * *", nextRun: base.Add(time.Minute)}
	ticks, nextRun, err := boundedDueTicks(sch, base.Add(time.Minute), 100)
	must(t, err)
	wantNext := utc(2026, 1, 15, 2, 0)
	wantTrue(t, len(ticks) == 0 && nextRun.Equal(wantNext), "ticks=%v next=%v", ticks, nextRun)
	ticks, _, err = boundedDueTicks(sch, wantNext, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(wantNext), "ticks=%v", ticks)
	ticks, _, err = boundedDueTicks(sch, utc(2026, 1, 15, 5, 0), 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(wantNext), "late ticks=%v", ticks)
}

func TestBoundedDueTicksCronMatchesInScheduleLocation(t *testing.T) {
	_ = mustVal(time.LoadLocation("America/New_York"))(t)
	nextRun := utc(2026, 1, 15, 7, 0)
	sch := durableSchedule{id: "daily-local", cronSpec: "0 2 * * *", tz: "America/New_York", nextRun: nextRun}
	ticks, _, err := boundedDueTicks(sch, nextRun, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(nextRun), "ny ticks=%v", ticks)
	utcSch := sch
	utcSch.tz, utcSch.nextRun = "", utc(2026, 1, 15, 2, 0)
	ticks, _, err = boundedDueTicks(utcSch, utcSch.nextRun, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(utcSch.nextRun), "utc ticks=%v", ticks)
}

func TestCronNonUTCTick(t *testing.T) {
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	assertNYCronFiresOnce(t, newTZScheduler(t, "tz"), "daily-local",
		time.Date(2026, 1, 15, 1, 0, 0, 0, loc), time.Date(2026, 1, 15, 2, 0, 0, 0, loc))
}

func TestCadenceChangeKeepsFiring(t *testing.T) {
	s := newTZScheduler(t, "cadence")
	base := utc(2026, 1, 15, 0, 0)
	must(t, s.Every("switch", time.Minute).Job("job", nil).RegisterAt(base))
	must(t, s.Cron("switch", "0 2 * * *").Job("job", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, s.queue)), 0)
	must(t, s.RunOnce(context.Background(), utc(2026, 1, 15, 2, 0)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestRegisterKeepsUTCCron(t *testing.T) {
	s := newTZScheduler(t, "wall-clock")
	must(t, s.Cron("nightly", "0 2 * * *").Job("job", nil).Register())
	var tz string
	must(t, s.queue.db.QueryRow("SELECT tz FROM "+s.queue.schedulerSchedulesTable()+" WHERE id='nightly'").Scan(&tz))
	wantEq(t, tz, "")
	wantEq(t, tzName(time.Local), "")
}

func TestTZNamePersistsOnlyLoadableZones(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata")
	}
	for loc, want := range map[*time.Location]string{time.UTC: "", time.Local: "", time.FixedZone("UTC-05", -5*3600): "", ny: "America/New_York"} {
		checkEq(t, tzName(loc), want)
	}
}
