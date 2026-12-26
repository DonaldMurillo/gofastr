package webhook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/db/sqlbusy"
)

// SQLInboundStore is a SQL-backed InboundStore over one table, on SQLite or
// Postgres.
type SQLInboundStore struct {
	db       *sql.DB
	table    string
	dialect  string
	nowFn    func() time.Time
	claimTTL time.Duration
}

func (s *SQLInboundStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *SQLInboundStore) ttl() time.Duration {
	if s.claimTTL > 0 {
		return s.claimTTL
	}
	return defaultInboundClaimTTL
}

// InboundSQLOption configures SQLInboundStore.
type InboundSQLOption func(*SQLInboundStore)

// WithInboundTable overrides the default "webhook_inbound" table name.
func WithInboundTable(name string) InboundSQLOption {
	return func(s *SQLInboundStore) { s.table = name }
}

// NewSQLInboundStore constructs a SQLInboundStore and ensures its table
// exists.
func NewSQLInboundStore(db *sql.DB, opts ...InboundSQLOption) (*SQLInboundStore, error) {
	if db == nil {
		return nil, errors.New("webhook: nil DB")
	}
	s := &SQLInboundStore{
		db:      db,
		table:   "webhook_inbound",
		dialect: "sqlite",
	}
	for _, opt := range opts {
		opt(s)
	}
	if !query.SafeTableName(s.table) {
		return nil, errors.New("webhook: unsafe inbound table name")
	}
	pg, err := query.ProbePostgresStrict(context.Background(), db)
	if err != nil {
		return nil, fmt.Errorf("webhook: detect dialect: %w", err)
	}
	if pg {
		s.dialect = "postgres"
	}
	if err := s.ensureTable(); err != nil {
		return nil, fmt.Errorf("ensure inbound table: %w", err)
	}
	s.registerData()
	return s, nil
}

func (s *SQLInboundStore) ensureTable() error {
	ts, blob, int64Col := "DATETIME", "BLOB", "INTEGER"
	if s.dialect == "postgres" {
		ts, blob, int64Col = "TIMESTAMPTZ", "BYTEA", "BIGINT"
	}
	createTable := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id                   TEXT PRIMARY KEY NOT NULL,
			source               TEXT NOT NULL,
			dedupe_key           TEXT NOT NULL DEFAULT '',
			headers              TEXT NOT NULL DEFAULT '{}',
			payload              %s NOT NULL,
			status               TEXT NOT NULL,
			attempts             INTEGER NOT NULL DEFAULT 0,
			last_error           TEXT NOT NULL DEFAULT '',
			received_at          %s NOT NULL,
			updated_at           %s NOT NULL,
			owner                TEXT NOT NULL DEFAULT '',
			dedupe_claimed_until %s NOT NULL DEFAULT 0
		)`, s.table, blob, ts, ts, int64Col)
	if _, err := s.db.Exec(createTable); err != nil {
		return err
	}
	if err := addColumns(s.db, s.dialect, s.table,
		"owner TEXT NOT NULL DEFAULT ''",
		fmt.Sprintf("dedupe_claimed_until %s NOT NULL DEFAULT 0", int64Col),
	); err != nil {
		return err
	}
	if err := s.reconcileDuplicateDedupeKeys(); err != nil {
		return err
	}
	for _, q := range s.inboundIndexStmts() {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	if s.dialect == "postgres" {
		return nil
	}
	return normalizeSQLiteTimes(s.db, s.table, "received_at", "updated_at")
}

func (s *SQLInboundStore) inboundIndexStmts() []string {
	sqlite := s.dialect == "sqlite"
	base := s.tableBaseName()
	return []string{
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (source, dedupe_key)",
			query.IndexOn(sqlite, query.FitIdent(base+"_dedupe_idx"), s.table)),
		fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s (source, dedupe_key) WHERE dedupe_key <> ''",
			query.IndexOn(sqlite, s.dedupeUniqueIdxName(), s.table)),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (status)",
			query.IndexOn(sqlite, query.FitIdent(base+"_status_idx"), s.table)),
	}
}

func (s *SQLInboundStore) tableBaseName() string {
	if i := strings.LastIndexByte(s.table, '.'); i >= 0 {
		return s.table[i+1:]
	}
	return s.table
}

// reconcileDuplicateDedupeKeys clears dedupe_key on duplicate rows from
// pre-upgrade databases while preserving all envelope rows and keeping one
// representative row per (source, dedupe_key) so the partial unique index can
// be created safely.
func (s *SQLInboundStore) reconcileDuplicateDedupeKeys() error {
	q := fmt.Sprintf(`UPDATE %s SET dedupe_key = ''
		WHERE dedupe_key <> ''
		  AND id NOT IN (
		    SELECT MIN(id) FROM %s WHERE dedupe_key <> '' GROUP BY source, dedupe_key
		  )`, s.table, s.table)
	_, err := s.db.Exec(q)
	return err
}

func (s *SQLInboundStore) registerData() {
	datexport.Register(datexport.DataExporter{
		Name: datexport.ScopedName("webhook_inbound", s.table), Source: "webhook", Table: s.table, PrimaryKey: "id",
		Columns: strings.Split(strings.ReplaceAll(inboundColumns, " ", ""), ","),
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: datexport.ScopedName("webhook_inbound", s.table), Source: "webhook", Table: s.table, Column: "owner",
		Mode: datexport.EraseDelete,
	})
}

// AddEnvelope inserts e. A duplicate non-empty (source, dedupe_key) returns
// ErrDuplicateDedupeKey.
func (s *SQLInboundStore) AddEnvelope(ctx context.Context, e InboundEnvelope) error {
	err := s.insertEnvelope(ctx, e, 0)
	if err != nil && e.DedupeKey != "" && s.isDedupeUniqueViolation(err) {
		return ErrDuplicateDedupeKey
	}
	return err
}

func (s *SQLInboundStore) insertEnvelope(ctx context.Context, e InboundEnvelope, claimUntil int64) error {
	headers, err := encodeHeaders(e.Headers)
	if err != nil {
		return err
	}
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, execErr := s.db.ExecContext(ctx, s.insert(), e.ID, e.Source, e.DedupeKey,
			headers, e.Payload, e.Status, e.Attempts, e.LastError, e.ReceivedAt.UTC(), e.UpdatedAt.UTC(), e.Owner, claimUntil)
		return execErr
	})
}

// ClaimEnvelope atomically reserves (e.Source, e.DedupeKey) as an in-flight
// claim until CommitDedupeKey or ReleaseDedupeKey is called.
func (s *SQLInboundStore) ClaimEnvelope(ctx context.Context, e InboundEnvelope) error {
	if e.DedupeKey == "" {
		return s.AddEnvelope(ctx, e)
	}
	for range 3 {
		now := s.now()
		nowNano := now.UnixNano()
		if err := s.reclaimExpiredClaim(ctx, e.Source, e.DedupeKey, now, nowNano); err != nil {
			return err
		}
		err := s.insertEnvelope(ctx, e, now.Add(s.ttl()).UnixNano())
		if err == nil {
			return nil
		}
		if !s.isDedupeUniqueViolation(err) {
			return err
		}
		retry, cerr := s.classifyDedupeConflict(ctx, e.Source, e.DedupeKey, nowNano)
		if !retry {
			return cerr
		}
	}
	return errDedupeInFlight
}

func (s *SQLInboundStore) reclaimExpiredClaim(ctx context.Context, source, key string, now time.Time, nowNano int64) error {
	q := fmt.Sprintf(`UPDATE %s
		SET dedupe_key = '', dedupe_claimed_until = %d, status = %s, last_error = 'ingest claim expired', updated_at = %s
		WHERE source = %s AND dedupe_key = %s
		  AND dedupe_claimed_until > 0 AND dedupe_claimed_until <= %s
		  AND status <> %s AND status <> %s`,
		s.table, inboundClaimExpired, s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4),
		s.placeholder(5), s.placeholder(6), s.placeholder(7))
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, InboundStatusFailed, now, source, key, nowNano,
			InboundStatusProcessing, InboundStatusProcessed)
		return err
	})
}

func (s *SQLInboundStore) classifyDedupeConflict(ctx context.Context, source, key string, nowNano int64) (retry bool, err error) {
	q := fmt.Sprintf("SELECT status, dedupe_claimed_until FROM %s WHERE source = %s AND dedupe_key = %s LIMIT 1",
		s.table, s.placeholder(1), s.placeholder(2))
	var status string
	var claimUntil int64
	if err := s.db.QueryRowContext(ctx, q, source, key).Scan(&status, &claimUntil); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if claimUntil == 0 {
		return false, ErrDuplicateDedupeKey
	}
	if status == InboundStatusProcessing || status == InboundStatusProcessed {
		_ = s.commitDedupeByKey(ctx, source, key)
		return false, ErrDuplicateDedupeKey
	}
	if claimUntil <= nowNano {
		return true, nil
	}
	return false, errDedupeInFlight
}

func (s *SQLInboundStore) commitDedupeByKey(ctx context.Context, source, key string) error {
	q := fmt.Sprintf("UPDATE %s SET dedupe_claimed_until = 0 WHERE source = %s AND dedupe_key = %s",
		s.table, s.placeholder(1), s.placeholder(2))
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, source, key)
		return err
	})
}

// CommitDedupeKey marks an in-flight claim as committed after Queue.Enqueue
// succeeds; an already-expired fenced claim is never un-fenced.
func (s *SQLInboundStore) CommitDedupeKey(ctx context.Context, id string) error {
	q := fmt.Sprintf("UPDATE %s SET dedupe_claimed_until = 0 WHERE id = %s AND dedupe_claimed_until > 0",
		s.table, s.placeholder(1))
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, id)
		return err
	})
}

// ReleaseDedupeKey atomically releases and fences an uncommitted in-flight
// claim after Queue.Enqueue fails or times out, leaving envelopes already
// claimed by a worker untouched so a late worker and a retry cannot both run.
func (s *SQLInboundStore) ReleaseDedupeKey(ctx context.Context, id, lastError string, now time.Time) error {
	q := fmt.Sprintf(`UPDATE %s
		SET dedupe_key = '', dedupe_claimed_until = %d, status = %s, last_error = %s, updated_at = %s
		WHERE id = %s AND dedupe_claimed_until > 0 AND status <> %s AND status <> %s`,
		s.table, inboundClaimExpired, s.placeholder(1), s.placeholder(2), s.placeholder(3),
		s.placeholder(4), s.placeholder(5), s.placeholder(6))
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, InboundStatusFailed, lastError, now.UTC(), id,
			InboundStatusProcessing, InboundStatusProcessed)
		return err
	})
}

func (s *SQLInboundStore) dedupeUniqueIdxName() string {
	return query.FitIdent(s.tableBaseName() + "_dedupe_uidx")
}

func (s *SQLInboundStore) isDedupeUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "23505" {
		return strings.Contains(strings.ToLower(msg), strings.ToLower(s.dedupeUniqueIdxName()))
	}
	return strings.Contains(msg, "UNIQUE constraint failed") && strings.Contains(msg, "dedupe_key")
}

// GetEnvelope returns (nil, nil) for an unknown id.
func (s *SQLInboundStore) GetEnvelope(ctx context.Context, id string) (*InboundEnvelope, error) {
	var e InboundEnvelope
	var headers string
	err := s.db.QueryRowContext(ctx, s.selectOne(), id).
		Scan(&e.ID, &e.Source, &e.DedupeKey, &headers, &e.Payload, &e.Status,
			&e.Attempts, &e.LastError, &e.ReceivedAt, &e.UpdatedAt, &e.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.Headers = decodeHeaders(headers)
	return &e, nil
}

// UpdateEnvelope writes e's status, error and headers, never its attempts, and
// never regresses a processed envelope.
func (s *SQLInboundStore) UpdateEnvelope(ctx context.Context, e InboundEnvelope) error {
	headers, err := encodeHeaders(e.Headers)
	if err != nil {
		return err
	}
	q := s.update(e.Status == InboundStatusProcessed)
	args := []any{e.DedupeKey, headers, e.Status, e.LastError, e.UpdatedAt.UTC(), e.ID}
	if e.Status != InboundStatusProcessed {
		q += ` AND status <> ` + s.placeholder(7)
		args = append(args, InboundStatusProcessed)
	}
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, args...)
		return err
	})
}

// RegisterDedupeKey sets the envelope's dedupe key and nothing else; a missing
// id matches no row.
func (s *SQLInboundStore) RegisterDedupeKey(ctx context.Context, id, key string) error {
	q := fmt.Sprintf("UPDATE %s SET dedupe_key = %s, dedupe_claimed_until = 0 WHERE id = %s",
		s.table, s.placeholder(1), s.placeholder(2))
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, q, key, id)
		return err
	})
}

// MarkEnvelopeProcessing marks an envelope processing and consumes one attempt
// in SQL; false for a missing, processed, or expired-claim-fenced one.
func (s *SQLInboundStore) MarkEnvelopeProcessing(ctx context.Context, id string) (bool, error) {
	q := fmt.Sprintf(
		"UPDATE %s SET status = %s, attempts = attempts + 1, last_error = '', updated_at = %s, dedupe_claimed_until = 0 WHERE id = %s",
		s.table, s.placeholder(1), s.placeholder(2), s.placeholder(3))
	args := []any{InboundStatusProcessing, time.Now().UTC(), id}
	q += " AND status <> " + s.placeholder(4) + " AND dedupe_claimed_until >= 0"
	args = append(args, InboundStatusProcessed)
	var n int64
	err := sqlbusy.Retry(ctx, func(ctx context.Context) error {
		res, err := s.db.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n == 1, err
}

// ListEnvelopes returns envelopes with status (empty for all), newest first,
// at most limit (0 for no cap).
func (s *SQLInboundStore) ListEnvelopes(ctx context.Context, status string, limit int) ([]InboundEnvelope, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s FROM %s", inboundColumns, s.table)
	var args []any
	n := 1
	if status != "" {
		fmt.Fprintf(&b, " WHERE status = %s", s.placeholder(n))
		args = append(args, status)
		n++
	}
	b.WriteString(" ORDER BY received_at DESC")
	if limit > 0 {
		fmt.Fprintf(&b, " LIMIT %s", s.placeholder(n))
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []InboundEnvelope
	for rows.Next() {
		var e InboundEnvelope
		var headers string
		if err := rows.Scan(&e.ID, &e.Source, &e.DedupeKey, &headers, &e.Payload,
			&e.Status, &e.Attempts, &e.LastError, &e.ReceivedAt, &e.UpdatedAt, &e.Owner); err != nil {
			return nil, err
		}
		e.Headers = decodeHeaders(headers)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SeenDedupeKey reports whether a committed (source, key) pair already exists.
func (s *SQLInboundStore) SeenDedupeKey(ctx context.Context, source, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	q := fmt.Sprintf("SELECT 1 FROM %s WHERE source = %s AND dedupe_key = %s AND dedupe_claimed_until = 0 LIMIT 1",
		s.table, s.placeholder(1), s.placeholder(2))
	var one int
	err := s.db.QueryRowContext(ctx, q, source, key).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ReapTerminalBefore deletes processed envelopes older than cutoff.
func (s *SQLInboundStore) ReapTerminalBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	return reapTerminalSQL(ctx, s.db, fmt.Sprintf(
		`DELETE FROM %s WHERE status = %s AND updated_at < %s`,
		s.table, s.placeholder(1), s.placeholder(2)),
		string(InboundStatusProcessed), cutoff)
}

const inboundColumns = "id, source, dedupe_key, headers, payload, status, attempts, last_error, received_at, updated_at, owner"

func (s *SQLInboundStore) insert() string {
	return fmt.Sprintf("INSERT INTO %s (%s, dedupe_claimed_until) VALUES (%s)",
		s.table, inboundColumns, placeholderList(12, s.placeholder))
}

func (s *SQLInboundStore) selectOne() string {
	return fmt.Sprintf("SELECT %s FROM %s WHERE id = %s", inboundColumns, s.table, s.placeholder(1))
}

func (s *SQLInboundStore) update(commitDedupe bool) string {
	commit := ""
	if commitDedupe {
		commit = ", dedupe_claimed_until = 0"
	}
	return fmt.Sprintf(`UPDATE %s SET
		dedupe_key = COALESCE(NULLIF(CAST(%s AS TEXT), ''), dedupe_key), headers = %s, status = %s, last_error = %s, updated_at = %s%s
		WHERE id = %s AND dedupe_claimed_until >= 0`,
		s.table,
		s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4), s.placeholder(5), commit,
		s.placeholder(6))
}

func (s *SQLInboundStore) placeholder(n int) string {
	if s.dialect == "postgres" {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

func encodeHeaders(h map[string]string) (string, error) {
	if len(h) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(h)
	if err != nil {
		return "", fmt.Errorf("webhook: marshal inbound headers: %w", err)
	}
	return string(b), nil
}

func decodeHeaders(s string) map[string]string {
	if s == "" || s == "{}" || s == "null" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

var _ InboundStore = (*SQLInboundStore)(nil)
