package queue

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/backoff"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/settle"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/db/sqlbusy"
)

// DBQueue is a SQL-backed queue on SQLite or Postgres, with a worker pool,
// leases, lanes, retries and replay.
type DBQueue struct {
	db      *sql.DB
	table   string
	dialect dbDialect
	logger  *slog.Logger

	handlers       map[string]Handler
	workers        int
	lease          time.Duration
	handlerTimeout time.Duration
	stop, stopped  chan struct{}
	started        bool
	mu             sync.RWMutex
	gate           func(jobType string) bool
	laneWorkers    map[string]int

	backoffBase, backoffMax, doneRetention time.Duration
	lastPrune                              time.Time
	retrySchedule                          []time.Duration
	scheduleSet                            bool
	jitter                                 float64
	jitterRand                             func() float64
	claimFailing                           atomic.Bool
	now                                    func() time.Time
	afterClaim                             func(Job)
}

type dbDialect int

const (
	dialectSQLite dbDialect = iota
	dialectPostgres
)

const (
	maxLastError   = 500
	donePruneEvery = time.Minute
	maxIdentLen    = 63
	liveUniqueKey  = "unique_key <> '' AND status IN ('pending', 'claimed')"
	gateDeferDelay = 100 * time.Millisecond
	claimRetries   = 3
)

// DBQueueOption configures DBQueue construction.
type DBQueueOption func(*DBQueue)

// WithTable overrides the default "queue_jobs" table name.
func WithTable(name string) DBQueueOption { return func(q *DBQueue) { q.table = name } }

// WithDBLaneWorkers adds n workers that claim only jobs of lane.
func WithDBLaneWorkers(lane string, n int) DBQueueOption {
	if n <= 0 {
		panic(fmt.Sprintf("queue.WithDBLaneWorkers: n must be > 0, got %d", n))
	}
	if lane == "" {
		panic("queue.WithDBLaneWorkers: lane must be non-empty (use WithWorkers for the default/shared pool)")
	}
	return func(q *DBQueue) { q.laneWorkers[lane] += n }
}

// WithWorkers sets the number of shared worker goroutines Start launches.
func WithWorkers(n int) DBQueueOption {
	return func(q *DBQueue) {
		if n >= 0 {
			q.workers = n
		}
	}
}

// WithDBHandlerTimeout caps one handler invocation's wall-clock budget.
func WithDBHandlerTimeout(d time.Duration) DBQueueOption {
	return func(q *DBQueue) { q.handlerTimeout = d }
}

// WithDBLogger sets the logger for handler failures and dead letters.
func WithDBLogger(l *slog.Logger) DBQueueOption {
	return func(q *DBQueue) {
		if l == nil {
			l = slog.Default()
		}
		q.logger = l
	}
}

// WithLeaseTimeout sets how long a claimed, unacked job stays in flight before
// another worker may claim it.
func WithLeaseTimeout(d time.Duration) DBQueueOption {
	return func(q *DBQueue) {
		if d > 0 {
			q.lease = d
		}
	}
}

// WithBackoff enables exponential retry backoff from base, capped at max.
func WithBackoff(base, max time.Duration) DBQueueOption {
	return func(q *DBQueue) { q.backoffBase, q.backoffMax = base, max }
}

// WithRetrySchedule sets the wait after each failed attempt from a fixed list
// instead of doubling, the last value reused.
func WithRetrySchedule(steps ...time.Duration) DBQueueOption {
	return func(q *DBQueue) { q.retrySchedule, q.scheduleSet = slices.Clone(steps), true }
}

// WithRetryJitter spreads each retry delay by plus or minus fraction of itself.
func WithRetryJitter(fraction float64) DBQueueOption {
	return func(q *DBQueue) { q.jitter = fraction }
}

// WithDoneRetention keeps an acked job for d, as status "done".
func WithDoneRetention(d time.Duration) DBQueueOption {
	return func(q *DBQueue) { q.doneRetention = max(d, 0) }
}

func (q *DBQueue) validateRetryPolicy() error {
	if q.scheduleSet {
		if len(q.retrySchedule) == 0 {
			return errors.New("queue: WithRetrySchedule needs at least one step")
		}
		for i, d := range q.retrySchedule {
			if d < 0 {
				return fmt.Errorf("queue: WithRetrySchedule step %d is negative (%s)", i, d)
			}
		}
		if q.backoffBase > 0 {
			return errors.New("queue: WithRetrySchedule and WithBackoff both set the retry delay; pick one")
		}
	}
	if math.IsNaN(q.jitter) || q.jitter < 0 || q.jitter > 1 {
		return fmt.Errorf("queue: WithRetryJitter fraction must be in [0, 1] (got %v)", q.jitter)
	}
	return nil
}

func (q *DBQueue) retryDelay(attempts int) time.Duration {
	var d time.Duration
	switch {
	case len(q.retrySchedule) > 0:
		d = backoff.At(q.retrySchedule, attempts)
	case q.backoffBase > 0:
		d = backoff.Exponential(q.backoffBase, q.backoffMax, attempts)
	default:
		return 0
	}
	if q.jitter > 0 {
		//gofastr:allow(recovercallback) package-test seam; production holds math/rand/v2.Float64, which cannot panic
		d = backoff.Jitter(d, q.jitter, q.jitterRand())
	}
	return d
}

// NewDBQueue constructs a DBQueue and ensures its backing table exists.
func NewDBQueue(db *sql.DB, opts ...DBQueueOption) (*DBQueue, error) {
	q := &DBQueue{
		db: db, table: "queue_jobs", logger: slog.Default(),
		handlers: map[string]Handler{}, laneWorkers: map[string]int{},
		workers: 1, lease: 5 * time.Minute,
		stop: make(chan struct{}), stopped: make(chan struct{}),
		now: time.Now, jitterRand: rand.Float64,
	}
	for _, opt := range opts {
		opt(q)
	}
	if err := leaseCoversBudget(q.lease, q.handlerTimeout); err != nil {
		return nil, err
	}
	if err := q.validateRetryPolicy(); err != nil {
		return nil, err
	}
	query.MustIdent(q.table)
	dialect, err := detectDBDialect(db)
	if err != nil {
		return nil, fmt.Errorf("queue: detect dialect: %w", err)
	}
	q.dialect = dialect
	if err := q.ensureTable(); err != nil {
		return nil, fmt.Errorf("ensure table: %w", err)
	}
	if err := q.normalizeLegacyTimestamps(context.Background()); err != nil {
		return nil, fmt.Errorf("normalize legacy timestamps: %w", err)
	}
	registerJobsTable(q.table)
	return q, nil
}

func detectDBDialect(db *sql.DB) (dbDialect, error) {
	pg, err := query.ProbePostgresStrict(context.Background(), db)
	if err != nil {
		return dialectSQLite, err
	}
	if pg {
		return dialectPostgres, nil
	}
	return dialectSQLite, nil
}

func (q *DBQueue) qt() string { return query.QuoteFolded(q.table) }

func (q *DBQueue) tsType() string {
	if q.dialect == dialectPostgres {
		return "TIMESTAMPTZ"
	}
	return "DATETIME"
}

// intType is the dialect's 64-bit integer column type: Postgres INTEGER
// is 32 bits, too narrow for a Go int on 64-bit hosts or a nanosecond duration.
func (q *DBQueue) intType() string {
	if q.dialect == dialectPostgres {
		return "BIGINT"
	}
	return "INTEGER"
}

func (q *DBQueue) ensureTable() error {
	tsType := q.tsType()
	if q.dialect == dialectPostgres {
		if err := query.RefuseCaseKeptTables(context.Background(), q.db, q.table,
			q.schedulerName("_scheduler_schedules"), q.schedulerName("_scheduler_occurrences"),
			q.schedulerName("_scheduler_leases")); err != nil {
			return fmt.Errorf("queue: %w", err)
		}
	}
	it := q.intType()
	stmt := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		id            TEXT PRIMARY KEY NOT NULL,
		occurrence_id TEXT NOT NULL DEFAULT '',
		type          TEXT NOT NULL,
		payload       TEXT,
		priority      %s NOT NULL DEFAULT 0,
		lane          TEXT NOT NULL DEFAULT '',
		attempts      %s NOT NULL DEFAULT 0,
		max_attempts  %s NOT NULL DEFAULT 3,
		created_at    %s NOT NULL,
		scheduled_at  %s NOT NULL,
		status        TEXT NOT NULL DEFAULT 'pending',
		claimed_at    %s,
		claim_token   TEXT NOT NULL DEFAULT '',
		user_id       TEXT NOT NULL DEFAULT '',
		unique_key    TEXT NOT NULL DEFAULT '',
		updated_at    %s,
		last_error    TEXT NOT NULL DEFAULT '',
		max_age_ns    %s NOT NULL DEFAULT 0,
		sequence_key  TEXT NOT NULL DEFAULT '',
		trace_parent  TEXT NOT NULL DEFAULT ''
	)`, q.qt(), it, it, it, tsType, tsType, tsType, tsType, it)
	if _, err := q.db.Exec(stmt); err != nil {
		return err
	}
	if err := q.ensureColumns(tsType); err != nil {
		return err
	}
	return q.ensureIndexes()
}

func (q *DBQueue) ensureColumns(tsType string) error {
	if err := q.widenPostgresInts(q.qt(), "priority", "attempts", "max_attempts"); err != nil {
		return err
	}
	// best-effort: the column already existing is the only expected failure.
	_, _ = q.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN claimed_at %s", q.qt(), tsType))
	_, _ = q.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN updated_at %s", q.qt(), tsType))
	for _, col := range []string{"lane", "occurrence_id", "claim_token", "user_id", "last_error", "unique_key", "sequence_key", "trace_parent"} {
		if err := q.addTableColumn(q.qt(), col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return q.addTableColumn(q.qt(), "max_age_ns", q.intType()+" NOT NULL DEFAULT 0")
}

func (q *DBQueue) ensureIndexes() error {
	specs := []struct {
		suffix, cols string
		unique       bool
	}{
		{"_dequeue_idx", "(status, scheduled_at, priority)", false},
		{"_lane_idx", "(lane, status, scheduled_at, priority)", false},
		{"_sequence_idx", "(sequence_key, status, created_at) WHERE sequence_key <> ''", false},
		{"_unique_idx", "(type, unique_key) WHERE " + liveUniqueKey, true},
		{"_sequence_claim_idx", "(sequence_key) WHERE sequence_key <> '' AND status = 'claimed'", true},
	}
	for _, ix := range specs {
		name := q.indexName(ix.suffix)
		safeIdx, err := query.SafeIdent(name)
		if err != nil {
			return fmt.Errorf("queue: invalid index name %q: %w", name, err)
		}
		kind := "INDEX"
		if ix.unique {
			kind = "UNIQUE INDEX"
		}
		stmt := fmt.Sprintf("CREATE %s IF NOT EXISTS %s %s",
			kind, query.IndexOn(q.dialect == dialectSQLite, query.QuoteIndexName(safeIdx), q.qt()), ix.cols)
		if _, err := q.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (q *DBQueue) indexName(suffix string) string {
	name := q.table + suffix
	if len(name) <= maxIdentLen {
		return name
	}
	sum := sha256.Sum256([]byte(q.table))
	tag := "_" + hex.EncodeToString(sum[:4])
	return q.table[:maxIdentLen-len(suffix)-len(tag)] + tag + suffix
}

func isUniqueViolation(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "UNIQUE constraint failed") || strings.Contains(err.Error(), "duplicate key value"))
}

func (q *DBQueue) addTableColumn(quotedTable, column, def string) error {
	ident, err := query.SafeIdent(column)
	if err != nil {
		return fmt.Errorf("queue: add column %q: %w", column, err)
	}
	if q.dialect == dialectPostgres {
		_, err = q.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s %s", quotedTable, ident, def))
		return err
	}
	_, err = q.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", quotedTable, ident, def))
	if err != nil && isDuplicateColumnErr(err) {
		return nil
	}
	return err
}

func (q *DBQueue) widenPostgresInts(table string, columns ...string) error {
	if q.dialect != dialectPostgres {
		return nil
	}
	rows, err := q.db.Query(`SELECT attname FROM pg_catalog.pg_attribute
		WHERE attrelid = $1::regclass AND atttypid = 'pg_catalog.int4'::regtype
		  AND attnum > 0 AND NOT attisdropped ORDER BY attnum`, table)
	if err != nil {
		return err
	}
	var alters []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			rows.Close()
			return err
		}
		if slices.Contains(columns, column) {
			alters = append(alters, "ALTER COLUMN "+query.QuoteFolded(column)+" TYPE BIGINT")
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil || len(alters) == 0 {
		return err
	}
	if _, err := q.db.Exec("ALTER TABLE " + table + " " + strings.Join(alters, ", ")); err != nil {
		return fmt.Errorf("widen queue columns in %s: %w", table, err)
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") || strings.Contains(msg, "already exists")
}

// RegisterHandler binds a job type to a handler.
func (q *DBQueue) RegisterHandler(jobType string, h Handler) {
	q.mu.Lock()
	q.handlers[jobType] = h
	q.mu.Unlock()
}

// SetLeaseTimeout adjusts the in-flight lease after construction.
func (q *DBQueue) SetLeaseTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	if err := leaseCoversBudget(d, q.handlerTimeout); err != nil {
		q.logger.Warn("queue: SetLeaseTimeout ignored; the lease is unchanged", "err", err.Error())
		return
	}
	q.mu.Lock()
	q.lease = d
	q.mu.Unlock()
}

func leaseCoversBudget(lease, handlerTimeout time.Duration) error {
	if handlerTimeout > 0 && lease <= handlerTimeout {
		return fmt.Errorf("queue: the claim lease (%s) must be longer than the handler budget WithDBHandlerTimeout(%s): "+
			"a handler still inside its budget would have its job re-claimed and run again; raise WithLeaseTimeout above it",
			lease, handlerTimeout)
	}
	return nil
}

// SetGate installs a gate the worker loop checks after it resolves a handler.
func (q *DBQueue) SetGate(gate func(jobType string) bool) {
	q.mu.Lock()
	q.gate = gate
	q.mu.Unlock()
}

func (q *DBQueue) release(ctx context.Context, job Job) error {
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		now := q.now().UTC()
		_, err := q.db.ExecContext(ctx,
			fmt.Sprintf(`UPDATE %s SET status='pending',
				attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END,
				scheduled_at = $1, updated_at = $2
				WHERE id = $3 AND status='claimed' AND claim_token = $4`, q.qt()),
			now.Add(gateDeferDelay), now, job.ID, job.ClaimToken)
		return err
	})
}

func (q *DBQueue) leaseTimeout() time.Duration {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.lease
}

func (q *DBQueue) handlerFor(jobType string) (Handler, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	h, ok := q.handlers[jobType]
	return h, ok
}

func (q *DBQueue) eligibleTypes() []string {
	q.mu.RLock()
	types := slices.Collect(maps.Keys(q.handlers))
	gate := q.gate
	q.mu.RUnlock()
	if gate == nil {
		return types
	}
	out := types[:0]
	for _, t := range types {
		if gateAllows(q.logger, gate, t, "") {
			out = append(out, t)
		}
	}
	return out
}

func gateAllows(logger *slog.Logger, gate func(jobType string) bool, jobType, jobID string) (allow bool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("queue: gate panic; failing closed",
				"job_type", textsafe.ScrubControlBytes(jobType),
				"job_id", textsafe.ScrubControlBytes(jobID),
				"panic", textsafe.Recovered(r))
			allow = false
		}
	}()
	return gate(jobType)
}

// Enqueue inserts a job.
func (q *DBQueue) Enqueue(ctx context.Context, job Job) error { return q.enqueueWith(ctx, q.db, job) }

// EnqueueTx inserts a job in tx, on the queue's own database; no worker sees it before tx commits.
func (q *DBQueue) EnqueueTx(ctx context.Context, tx *sql.Tx, job Job) error {
	return q.enqueueWith(ctx, tx, job)
}

// Dequeue claims the highest-priority eligible job in one atomic step.
func (q *DBQueue) Dequeue(ctx context.Context, types ...string) (Job, error) {
	return q.dequeue(ctx, "", types)
}

func (q *DBQueue) dequeue(ctx context.Context, lane string, types []string) (Job, error) {
	// Reclaim only leases the MaxAge sweep could have examined.
	now := q.now().UTC()
	cutoff := now.Add(-q.leaseTimeout())
	if err := q.deadLetterExpiredFinalClaims(ctx, now, cutoff); err != nil {
		return Job{}, err
	}
	if err := q.pruneDone(ctx); err != nil {
		return Job{}, err
	}
	for range claimRetries {
		var job Job
		var err error
		if q.dialect == dialectPostgres {
			job, err = q.dequeuePostgres(ctx, lane, types, cutoff)
		} else {
			job, err = q.dequeueSQLite(ctx, lane, types, cutoff)
		}
		if !isUniqueViolation(err) {
			return job, err
		}
	}
	return Job{}, ErrNoJob
}

type expiredClaim struct {
	id, jobType           string
	attempts, maxAttempts int
	maxAge                time.Duration
	createdAt             any
}

func (q *DBQueue) expiredClaims(ctx context.Context, cutoff time.Time) ([]expiredClaim, error) {
	rows, err := q.db.QueryContext(ctx, fmt.Sprintf(
		`SELECT id, type, attempts, max_attempts, max_age_ns, created_at FROM %s
		WHERE status='claimed' AND claimed_at IS NOT NULL AND claimed_at <= $1
		AND (attempts >= max_attempts OR max_age_ns > 0)`, q.qt()), cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []expiredClaim
	for rows.Next() {
		var s expiredClaim
		if err := rows.Scan(&s.id, &s.jobType, &s.attempts, &s.maxAttempts, &s.maxAge, &s.createdAt); err != nil {
			return nil, err
		}
		found = append(found, s)
	}
	return found, rows.Err()
}

func (q *DBQueue) deadLetterExpiredFinalClaims(ctx context.Context, now, cutoff time.Time) error {
	found, err := q.expiredClaims(ctx, cutoff)
	if err != nil {
		return err
	}
	base := fmt.Sprintf(`UPDATE %s SET status='failed', updated_at=$1, last_error=$2
		WHERE id=$3 AND status='claimed' AND claimed_at IS NOT NULL AND claimed_at <= $4 AND `, q.qt())
	finalStmt, agedStmt := base+"attempts >= max_attempts", base+"max_age_ns > 0"
	for _, s := range found {
		stmt, reason, logMsg := finalStmt, leaseExpiredError, "queue: lease expired on final attempt; job dead-lettered"
		if s.attempts < s.maxAttempts {
			created, err := query.ParseDBTime(s.createdAt)
			if err != nil || !pastMaxAge(Job{CreatedAt: created, MaxAge: s.maxAge}, now) {
				continue
			}
			stmt, reason, logMsg = agedStmt, leaseExpiredPastMaxAgeError, "queue: lease expired past MaxAge; job dead-lettered"
		}
		res, err := q.db.ExecContext(ctx, stmt, now, reason, s.id, cutoff)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			q.logger.Error(logMsg, "job_id", textsafe.ScrubControlBytes(s.id),
				"job_type", textsafe.ScrubControlBytes(s.jobType), "attempt", s.attempts, "max_attempts", s.maxAttempts)
		}
	}
	return nil
}

const (
	leaseExpiredError           = "lease expired on the final attempt: the worker stopped (crash, kill, or a handler that outran the lease) before it settled the job"
	leaseExpiredPastMaxAgeError = "lease expired past MaxAge: the worker stopped (crash, kill, or a handler that outran the lease) before it settled the job, and the job is too old to retry"
)

func (q *DBQueue) pruneDone(ctx context.Context) error {
	if q.doneRetention <= 0 {
		return nil
	}
	now := q.now().UTC()
	q.mu.Lock()
	due := q.lastPrune.IsZero() || now.Sub(q.lastPrune) >= donePruneEvery
	if due {
		q.lastPrune = now
	}
	q.mu.Unlock()
	if !due {
		return nil
	}
	_, err := q.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE status='done' AND updated_at <= $1`, q.qt()), now.Add(-q.doneRetention))
	return err
}

func (q *DBQueue) dequeuePostgres(ctx context.Context, lane string, types []string, cutoff time.Time) (Job, error) {
	where, args := q.eligibleWhere(types, 3, lane, cutoff)
	token := randomID()
	sqlStr := fmt.Sprintf(`UPDATE %s SET status='claimed', claimed_at=$1, updated_at=$1, claim_token=$2, attempts = attempts + 1
		WHERE id = (
			SELECT id FROM %s AS cand
			WHERE %s
			ORDER BY priority DESC, created_at ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+jobColumns, q.qt(), q.qt(), where)
	job, err := scanJob(q.db.QueryRowContext(ctx, sqlStr, append([]any{q.now().UTC(), token}, args...)...))
	if err != nil {
		return Job{}, err
	}
	job.ClaimToken = token
	return job, nil
}

func (q *DBQueue) dequeueSQLite(ctx context.Context, lane string, types []string, cutoff time.Time) (Job, error) {
	conn, err := q.db.Conn(ctx)
	if err != nil {
		return Job{}, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return Job{}, err
	}
	committed := false
	defer func() {
		if !committed {
			//gofastr:allow(poisonedconn) SQLite BEGIN IMMEDIATE claim: since SQLite 3.7.11 ROLLBACK aborts pending reads instead of failing, so its error here means no transaction is left active, and retiring the conn would only drop a :memory: database
			if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil && q.logger != nil {
				q.logger.Warn("queue: rolling back an abandoned claim", "err", err)
			}
		}
	}()
	where, args := q.eligibleWhere(types, 1, lane, cutoff)
	pickSQL := fmt.Sprintf(`SELECT `+jobColumns+` FROM %s AS cand WHERE %s ORDER BY priority DESC, created_at ASC LIMIT 1`, q.qt(), where)
	job, err := scanJob(conn.QueryRowContext(ctx, pickSQL, args...))
	if err != nil {
		return Job{}, err
	}
	token := randomID()
	if _, err := conn.ExecContext(ctx,
		fmt.Sprintf(`UPDATE %s SET status='claimed', claimed_at=$1, updated_at=$1, claim_token=$2, attempts = attempts + 1 WHERE id = $3`, q.qt()),
		q.now().UTC(), token, job.ID,
	); err != nil {
		return Job{}, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return Job{}, err
	}
	committed = true
	job.Attempts++
	job.ClaimToken = token
	return job, nil
}

func (q *DBQueue) eligibleWhere(types []string, startIdx int, lane string, cutoff time.Time) (string, []any) {
	args := []any{cutoff, q.now().UTC()}
	leaseIdx, schedIdx, idx := startIdx, startIdx+1, startIdx+2
	status := fmt.Sprintf("(status='pending' OR (status='claimed' AND claimed_at IS NOT NULL AND claimed_at <= $%d AND attempts < max_attempts))", leaseIdx)
	parts := []string{status, "scheduled_at <= $" + strconv.Itoa(schedIdx), q.sequenceClear()}
	if lane != "" {
		parts, args, idx = append(parts, "lane = $"+strconv.Itoa(idx)), append(args, lane), idx+1
	}
	if len(types) > 0 {
		ph := make([]string, len(types))
		for i, t := range types {
			ph[i], args, idx = "$"+strconv.Itoa(idx), append(args, t), idx+1
		}
		parts = append(parts, "type IN ("+strings.Join(ph, ", ")+")")
	}
	return strings.Join(parts, " AND "), args
}

func (q *DBQueue) sequenceClear() string {
	return fmt.Sprintf(`(cand.sequence_key = '' OR NOT EXISTS (
		SELECT 1 FROM %s AS seq
		WHERE seq.sequence_key = cand.sequence_key AND seq.id <> cand.id
		AND (seq.status = 'claimed' OR (cand.status = 'pending' AND seq.status = 'pending'
			AND (seq.created_at < cand.created_at OR (seq.created_at = cand.created_at AND seq.id < cand.id))))))`, q.qt())
}

// Ack removes the job, or marks it done under WithDoneRetention.
func (q *DBQueue) Ack(ctx context.Context, job Job) error {
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		if q.doneRetention > 0 {
			_, err := q.db.ExecContext(ctx,
				fmt.Sprintf(`UPDATE %s SET status='done', updated_at=$1 WHERE id = $2 AND status='claimed' AND claim_token = $3`, q.qt()),
				q.now().UTC(), job.ID, job.ClaimToken)
			return err
		}
		_, err := q.db.ExecContext(ctx,
			fmt.Sprintf(`DELETE FROM %s WHERE id = $1 AND status='claimed' AND claim_token = $2`, q.qt()),
			job.ID, job.ClaimToken)
		return err
	})
}

// Nack returns a claimed job to pending while it has attempts left, and
// dead-letters it on the last one.
func (q *DBQueue) Nack(ctx context.Context, job Job) error {
	_, err := q.settleFailure(ctx, job, nil)
	return err
}

func lastErrorText(reason error) string {
	if reason == nil {
		return ""
	}
	msg := textsafe.StorableText(reason.Error())
	if r := []rune(msg); len(r) > maxLastError {
		return string(r[:maxLastError-1]) + "…"
	}
	return msg
}

func (q *DBQueue) settleFailure(ctx context.Context, job Job, reason error) (dead bool, err error) {
	now, lastError := q.now().UTC(), lastErrorText(reason)
	var stored Job
	var createdAt any
	err = sqlbusy.Retry(ctx, func(ctx context.Context) error {
		return q.db.QueryRowContext(ctx,
			fmt.Sprintf("SELECT attempts, max_attempts, max_age_ns, created_at FROM %s WHERE id = $1 AND status='claimed' AND claim_token = $2", q.qt()),
			job.ID, job.ClaimToken).Scan(&stored.Attempts, &stored.MaxAttempts, &stored.MaxAge, &createdAt)
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if stored.CreatedAt, err = parseJobTime(job.ID, "created_at", createdAt); err != nil {
		return false, err
	}
	next, dead := retryAt(stored, reason, now, q.retryDelay(stored.Attempts))
	if dead {
		stmt := fmt.Sprintf(`UPDATE %s SET status='failed', updated_at = $1,
			last_error = CASE WHEN $2 = '' THEN last_error ELSE $2 END
			WHERE id = $3 AND status='claimed' AND claim_token = $4`, q.qt())
		n, err := sqlbusy.Exec(ctx, func(ctx context.Context) (int64, error) {
			res, err := q.db.ExecContext(ctx, stmt, now, lastError, job.ID, job.ClaimToken)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		})
		return n > 0 && err == nil, err
	}
	stmt := fmt.Sprintf(`UPDATE %s SET status='pending', scheduled_at=$1, updated_at = $2,
		last_error = CASE WHEN $3 = '' THEN last_error ELSE $3 END
		WHERE id = $4 AND status='claimed' AND claim_token = $5`, q.qt())
	err = sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := q.db.ExecContext(ctx, stmt, next, now, lastError, job.ID, job.ClaimToken)
		return err
	})
	return false, err
}

// Replay implements Replayable.
func (q *DBQueue) Replay(ctx context.Context, jobID string) error {
	_, err := q.ReplayJob(ctx, jobID)
	return err
}

// ReplayJob implements ReplayReporter.
func (q *DBQueue) ReplayJob(ctx context.Context, jobID string) (bool, error) {
	stmt := fmt.Sprintf("UPDATE %s SET status='pending', attempts=0, scheduled_at=$1, updated_at=$1 WHERE id=$2 AND status='failed'", q.qt())
	res, err := q.db.ExecContext(ctx, stmt, q.now().UTC(), jobID)
	if isUniqueViolation(err) {
		return false, fmt.Errorf("%w: replay %s", ErrDuplicateJob, jobID)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListJobs implements Browsable.
func (q *DBQueue) ListJobs(ctx context.Context, status string, limit, offset int) ([]Job, error) {
	if limit <= 0 {
		limit = 100
	}
	base := fmt.Sprintf(`SELECT id, occurrence_id, type, payload, priority, lane, attempts,
		max_attempts, created_at, scheduled_at, status, updated_at, last_error, unique_key, max_age_ns, sequence_key, user_id, trace_parent FROM %s`, q.qt())
	var args []any
	if status != "" && status != "all" {
		base, args = base+" WHERE status = $1", append(args, status)
	}
	base += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d OFFSET %d", limit, max(offset, 0))
	rows, err := q.db.QueryContext(ctx, base, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanListedJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func parseJobTime(id, field string, raw any) (time.Time, error) {
	t, err := query.ParseDBTime(raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("queue: decode job %q %s: %w", id, field, err)
	}
	return t, nil
}

func scanListedJob(rows *sql.Rows) (Job, error) {
	var j Job
	var payload sql.NullString
	var createdAt, scheduledAt, updatedAt any
	if err := rows.Scan(&j.ID, &j.OccurrenceID, &j.Type, &payload, &j.Priority,
		&j.Lane, &j.Attempts, &j.MaxAttempts, &createdAt, &scheduledAt,
		&j.Status, &updatedAt, &j.LastError, &j.UniqueKey, &j.MaxAge, &j.SequenceKey, &j.UserID, &j.TraceParent); err != nil {
		return Job{}, err
	}
	var err error
	if j.CreatedAt, err = parseJobTime(j.ID, "created_at", createdAt); err != nil {
		return Job{}, err
	}
	if j.ScheduledAt, err = parseJobTime(j.ID, "scheduled_at", scheduledAt); err != nil {
		return Job{}, err
	}
	j.UpdatedAt = j.CreatedAt
	if updatedAt != nil {
		if j.UpdatedAt, err = parseJobTime(j.ID, "updated_at", updatedAt); err != nil {
			return Job{}, err
		}
	}
	if payload.Valid {
		j.Payload = []byte(payload.String)
	}
	return j, nil
}

// Stats implements Browsable.
func (q *DBQueue) Stats(ctx context.Context) (JobStats, error) {
	rows, err := q.db.QueryContext(ctx, fmt.Sprintf("SELECT status, COUNT(*) FROM %s GROUP BY status", q.qt()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := JobStats{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

var (
	_ Queue          = (*DBQueue)(nil)
	_ Browsable      = (*DBQueue)(nil)
	_ Replayable     = (*DBQueue)(nil)
	_ ReplayReporter = (*DBQueue)(nil)
)

// Close stops worker goroutines started by Start. Idempotent.
func (q *DBQueue) Close() error {
	q.mu.Lock()
	select {
	case <-q.stop:
		q.mu.Unlock()
		return nil
	default:
		close(q.stop)
	}
	started := q.started
	q.mu.Unlock()
	if started {
		<-q.stopped
	}
	return nil
}

// Start launches the shared workers and one goroutine per lane worker.
func (q *DBQueue) Start(ctx context.Context) {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	select {
	case <-q.stop:
		q.mu.Unlock()
		return
	default:
	}
	q.started = true
	q.mu.Unlock()

	total := q.workers
	for _, n := range q.laneWorkers {
		total += n
	}
	go func() {
		defer close(q.stopped)
		done := make(chan struct{}, total)
		for range q.workers {
			go q.superviseWorker(ctx, "", done)
		}
		for _, lane := range slices.Sorted(maps.Keys(q.laneWorkers)) {
			for range q.laneWorkers[lane] {
				go q.superviseWorker(ctx, lane, done)
			}
		}
		for range total {
			<-done
		}
	}()
}

func (q *DBQueue) stoppedOrCancelled(ctx context.Context) bool {
	select {
	case <-q.stop:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func (q *DBQueue) superviseWorker(ctx context.Context, lane string, done chan<- struct{}) {
	defer func() { done <- struct{}{} }()
	for !q.stoppedOrCancelled(ctx) {
		if q.runWorker(ctx, lane) || q.waitPoll(ctx, 100*time.Millisecond) {
			return
		}
	}
}

func (q *DBQueue) runWorker(ctx context.Context, lane string) (clean bool) {
	defer func() {
		if r := recover(); r != nil {
			q.logger.Error("queue: worker panic recovered; respawning after backoff",
				"lane", textsafe.SanitizeControlBytes(lane), "panic", textsafe.Recovered(r), "stack", string(debug.Stack()))
			clean = false
		}
	}()
	q.workerLoop(ctx, lane)
	return true
}

func (q *DBQueue) waitPoll(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-q.stop:
		return true
	case <-ctx.Done():
		return true
	case <-t.C:
		return false
	}
}

func (q *DBQueue) workerLoop(ctx context.Context, lane string) {
	const pollInterval = 100 * time.Millisecond
	for !q.stoppedOrCancelled(ctx) {
		types := q.eligibleTypes()
		if len(types) == 0 {
			if q.waitPoll(ctx, pollInterval) {
				return
			}
			continue
		}
		job, err := q.dequeue(ctx, lane, types)
		if err != nil {
			q.recordDequeueError(ctx, err)
			if q.waitPoll(ctx, pollInterval) {
				return
			}
			continue
		}
		q.noteClaimOK()
		if q.runClaimedJob(ctx, job) {
			return
		}
	}
}

func (q *DBQueue) recordDequeueError(ctx context.Context, err error) {
	if errors.Is(err, ErrNoJob) {
		q.noteClaimOK()
	} else if ctx.Err() == nil {
		q.noteClaimErr(err)
	}
}

func (q *DBQueue) runClaimedJob(ctx context.Context, job Job) bool {
	if q.afterClaim != nil {
		//gofastr:allow(recovercallback) package-test seam, nil in production; a panicking test hook should fail its test
		q.afterClaim(job)
	}
	h, ok := q.handlerFor(job.Type)
	if !ok {
		q.settleMissingHandler(ctx, job)
		return false
	}
	if !q.jobGateAllows(job) {
		q.handBack(ctx, job)
		return false
	}
	if ctx.Err() != nil {
		q.handBack(ctx, job)
		return true
	}
	if err := q.runHandler(ctx, h, job); err != nil {
		return q.handleJobFailure(ctx, job, err)
	}
	settleCtx, cancel := settle.Context(ctx)
	if err := q.Ack(settleCtx, job); err != nil {
		q.logger.Warn("queue: ack failed", "job_id", textsafe.ScrubControlBytes(job.ID), "err", scrubErr(err))
	}
	cancel()
	return false
}

func (q *DBQueue) jobGateAllows(job Job) bool {
	q.mu.RLock()
	gate := q.gate
	q.mu.RUnlock()
	return gate == nil || gateAllows(q.logger, gate, job.Type, job.ID)
}

func (q *DBQueue) settleMissingHandler(ctx context.Context, job Job) {
	settleCtx, cancel := settle.Context(ctx)
	defer cancel()
	dead, err := q.settleFailure(settleCtx, job, fmt.Errorf("%w: no handler registered for job type %q", ErrPermanent, job.Type))
	if err != nil {
		q.logger.Warn("queue: dead-lettering a job with no handler failed; it reruns when its lease expires",
			"job_id", textsafe.ScrubControlBytes(job.ID), "err", scrubErr(err))
		return
	}
	if dead {
		q.logger.Error("queue: no handler registered; job dead-lettered",
			"job_id", textsafe.ScrubControlBytes(job.ID), "job_type", textsafe.ScrubControlBytes(job.Type))
	}
}

func (q *DBQueue) handleJobFailure(ctx context.Context, job Job, err error) bool {
	jobID, jobType := textsafe.ScrubControlBytes(job.ID), textsafe.ScrubControlBytes(job.Type)
	if ctx.Err() != nil && !errors.Is(err, ErrPermanent) {
		q.logger.Info("queue: shutdown interrupted a handler; job handed back", "job_id", jobID, "job_type", jobType, "err", scrubErr(err))
		q.handBack(ctx, job)
		return true
	}
	q.logger.Warn("queue: handler failed", "job_id", jobID, "job_type", jobType,
		"attempt", job.Attempts, "max_attempts", job.MaxAttempts, "err", scrubErr(err))
	settleCtx, cancel := settle.Context(ctx)
	dead, serr := q.settleFailure(settleCtx, job, err)
	cancel()
	if serr != nil {
		q.logger.Warn("queue: nack failed", "job_id", jobID, "err", scrubErr(serr))
		return false
	}
	if dead {
		q.logger.Error("queue: job dead-lettered", "job_id", jobID, "job_type", jobType,
			"attempt", job.Attempts, "max_attempts", job.MaxAttempts, "err", scrubErr(err))
	}
	return false
}

func (q *DBQueue) handBack(ctx context.Context, job Job) {
	settleCtx, cancel := settle.Context(ctx)
	defer cancel()
	if err := q.release(settleCtx, job); err != nil {
		q.logger.Warn("queue: handing back an unstarted job failed; it reruns when its lease expires",
			"job_id", textsafe.ScrubControlBytes(job.ID), "err", scrubErr(err))
	}
}

func (q *DBQueue) noteClaimErr(err error) {
	if q.claimFailing.CompareAndSwap(false, true) {
		q.logger.Error("queue: claiming jobs failed; no job runs until this clears (workers retry every poll)",
			"table", q.table, "err", err)
	}
}

func (q *DBQueue) noteClaimOK() {
	if q.claimFailing.CompareAndSwap(true, false) {
		q.logger.Info("queue: claiming jobs recovered", "table", q.table)
	}
}

func (q *DBQueue) runHandler(ctx context.Context, h Handler, job Job) error {
	q.mu.RLock()
	timeout := q.handlerTimeout
	q.mu.RUnlock()
	if timeout <= 0 {
		return invokeRecovering(ctx, q.logger, h, job)
	}
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return invokeWithTimeout(hctx, q.logger, h, job, timeout,
		"queue: handler for %q exceeded its %s budget (context cancelled; job nacked and retried)")
}

const jobColumns = "id, occurrence_id, type, payload, priority, lane, attempts, max_attempts, created_at, scheduled_at, user_id, unique_key, max_age_ns, sequence_key, trace_parent"

func scanJob(row interface{ Scan(dest ...any) error }) (Job, error) {
	var job Job
	var payload, lane, userID, traceParent sql.NullString
	var createdAt, scheduledAt any
	if err := row.Scan(
		&job.ID, &job.OccurrenceID, &job.Type, &payload,
		&job.Priority, &lane, &job.Attempts, &job.MaxAttempts,
		&createdAt, &scheduledAt, &userID, &job.UniqueKey,
		&job.MaxAge, &job.SequenceKey, &traceParent,
	); err != nil {
		if err == sql.ErrNoRows {
			return Job{}, ErrNoJob
		}
		return Job{}, err
	}
	var err error
	if job.CreatedAt, err = parseJobTime(job.ID, "created_at", createdAt); err != nil {
		return Job{}, err
	}
	if job.ScheduledAt, err = parseJobTime(job.ID, "scheduled_at", scheduledAt); err != nil {
		return Job{}, err
	}
	if payload.Valid && payload.String != "" {
		job.Payload = json.RawMessage(payload.String)
	}
	job.Lane, job.UserID, job.TraceParent = lane.String, userID.String, traceParent.String
	return job, nil
}

func (q *DBQueue) sweepUserJobs(ctx context.Context, userID string) (int, error) {
	res, err := q.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, q.qt()), userID)
	if err != nil {
		return 0, fmt.Errorf("queue: erase %s jobs: %w", q.table, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("queue: erase %s jobs: %w", q.table, err)
	}
	return int(n), nil
}
