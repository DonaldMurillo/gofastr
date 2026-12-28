package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ProviderAttempt is one provider HTTP call with its token counts and estimated cost.
type ProviderAttempt struct {
	ID                                                                 int64
	Session, Provider, Model, RequestID, TerminatedReason              string
	Turn, InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int
	StartedAt, EndedAt                                                 time.Time
	EstimatedUSD                                                       float64
}

const attemptsSchema = `CREATE TABLE IF NOT EXISTS provider_attempts (
	id INTEGER PRIMARY KEY AUTOINCREMENT, session TEXT NOT NULL, turn INTEGER NOT NULL, provider TEXT NOT NULL, model TEXT NOT NULL, request_id TEXT,
	started_at TEXT NOT NULL, ended_at TEXT NOT NULL, terminated_reason TEXT NOT NULL,
	input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL, estimated_usd REAL NOT NULL);
CREATE INDEX IF NOT EXISTS idx_attempts_session_turn ON provider_attempts (session, turn);
CREATE INDEX IF NOT EXISTS idx_attempts_request_id ON provider_attempts (request_id);
CREATE INDEX IF NOT EXISTS idx_attempts_started_at ON provider_attempts (started_at);
CREATE TABLE IF NOT EXISTS reconciliations (
	id INTEGER PRIMARY KEY AUTOINCREMENT, provider TEXT NOT NULL, period_start TEXT NOT NULL, period_end TEXT NOT NULL,
	upstream_usd REAL NOT NULL, local_usd REAL NOT NULL, variance_usd REAL NOT NULL, ran_at TEXT NOT NULL);`

// EnsureAttemptsSchema creates the provider_attempts and reconciliations tables if missing.
func (s *Store) EnsureAttemptsSchema(ctx context.Context) error {
	_, err := s.execLocked(ctx, attemptsSchema)
	return err
}

// RecordAttempt inserts a provider_attempts row and returns its id.
func (s *Store) RecordAttempt(ctx context.Context, a ProviderAttempt) (int64, error) {
	return s.execCount(ctx, sql.Result.LastInsertId, `INSERT INTO provider_attempts(session, turn, provider, model, request_id, started_at, ended_at, terminated_reason, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, estimated_usd) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Session, a.Turn, a.Provider, a.Model, a.RequestID, tsFormat(a.StartedAt), tsFormat(a.EndedAt),
		a.TerminatedReason, a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens, a.EstimatedUSD)
}

// AttemptsForTurn returns the attempts of one turn, oldest first.
func (s *Store) AttemptsForTurn(ctx context.Context, session string, turn int) ([]ProviderAttempt, error) {
	return querySlice(ctx, s.db,
		`SELECT id, session, turn, provider, model, request_id, started_at, ended_at, terminated_reason, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, estimated_usd FROM provider_attempts WHERE session = ? AND turn = ? ORDER BY started_at ASC`,
		func(r *sql.Rows) (ProviderAttempt, error) {
			var a ProviderAttempt
			var sAt, eAt string
			err := r.Scan(&a.ID, &a.Session, &a.Turn, &a.Provider, &a.Model, &a.RequestID, &sAt, &eAt,
				&a.TerminatedReason, &a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.EstimatedUSD)
			a.StartedAt, a.EndedAt = tsParse(sAt), tsParse(eAt)
			return a, err
		}, session, turn)
}

// Reconciliation is one comparison of upstream-billed and locally estimated USD.
type Reconciliation struct {
	ID                                 int64
	Provider                           string
	PeriodStart, PeriodEnd, RanAt      time.Time
	UpstreamUSD, LocalUSD, VarianceUSD float64
}

// SaveReconciliation stores r with VarianceUSD recomputed as UpstreamUSD - LocalUSD.
func (s *Store) SaveReconciliation(ctx context.Context, r Reconciliation) (int64, error) {
	r.VarianceUSD = r.UpstreamUSD - r.LocalUSD
	return s.execCount(ctx, sql.Result.LastInsertId,
		`INSERT INTO reconciliations(provider, period_start, period_end, upstream_usd, local_usd, variance_usd, ran_at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		r.Provider, tsFormat(r.PeriodStart), tsFormat(r.PeriodEnd), r.UpstreamUSD, r.LocalUSD, r.VarianceUSD, tsFormat(time.Now()))
}

// LocalCostInPeriod sums the estimated USD of one provider's attempts that started and ended inside [start, end].
func (s *Store) LocalCostInPeriod(ctx context.Context, provider string, start, end time.Time) (float64, error) {
	var usd float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(estimated_usd), 0) FROM provider_attempts WHERE provider = ? AND started_at >= ? AND ended_at <= ?`,
		provider, tsFormat(start), tsFormat(end)).Scan(&usd)
	return usd, err
}

// UpstreamUsageFetcher reads a provider's billed USD for a period.
type UpstreamUsageFetcher interface {
	Name() string
	FetchUsageUSD(ctx context.Context, start, end time.Time) (float64, error)
}

// ReconcileNow compares the fetcher's billed USD with the local estimate over the last period and saves the result.
func (s *Store) ReconcileNow(ctx context.Context, fetcher UpstreamUsageFetcher, period time.Duration) (Reconciliation, error) {
	end := time.Now().UTC()
	start := end.Add(-period)
	upstream, err := fetcher.FetchUsageUSD(ctx, start, end)
	if err != nil {
		return Reconciliation{}, fmt.Errorf("reconcile: fetch upstream: %w", err)
	}
	local, err := s.LocalCostInPeriod(ctx, fetcher.Name(), start, end)
	if err != nil {
		return Reconciliation{}, err
	}
	r := Reconciliation{Provider: fetcher.Name(), PeriodStart: start, PeriodEnd: end, UpstreamUSD: upstream, LocalUSD: local, VarianceUSD: upstream - local}
	_, err = s.SaveReconciliation(ctx, r)
	return r, err
}

// ErrNoReconciliations reports that no reconciliation has been recorded.
var ErrNoReconciliations = errors.New("sqlite: no reconciliations recorded")
