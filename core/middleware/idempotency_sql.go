package middleware

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
)

// SQLIdempotencyStore is an IdempotencyStore on a SQLite or Postgres table, created on first use and registered for App.ExportData and App.EraseUserData by its principal column.
type SQLIdempotencyStore struct {
	db               *sql.DB
	table, dialect   string
	ttl, inFlightTTL time.Duration
	dialectPinned    bool
	lastReapUnix     atomic.Int64
}

// SQLIdempotencyOption configures the SQL store.
type SQLIdempotencyOption func(*SQLIdempotencyStore)

// WithSQLIdempotencyTable overrides the default "idempotency_keys" table name.
func WithSQLIdempotencyTable(name string) SQLIdempotencyOption {
	return func(s *SQLIdempotencyStore) { s.table = name }
}

// WithSQLIdempotencyTTL sets the cached-response TTL; d <= 0 keeps 24h.
func WithSQLIdempotencyTTL(d time.Duration) SQLIdempotencyOption {
	return func(s *SQLIdempotencyStore) { s.ttl = positiveOr(d, s.ttl) }
}

// WithSQLIdempotencyInFlightTTL sets how long an in-flight claim holds its key; d <= 0 keeps 30s.
func WithSQLIdempotencyInFlightTTL(d time.Duration) SQLIdempotencyOption {
	return func(s *SQLIdempotencyStore) { s.inFlightTTL = positiveOr(d, s.inFlightTTL) }
}

// InFlightTTL implements InFlightTTLStore.
func (s *SQLIdempotencyStore) InFlightTTL() time.Duration { return s.inFlightTTL }

// WithSQLIdempotencyDialect pins the dialect ("postgres" or "sqlite") instead of probing the DB.
func WithSQLIdempotencyDialect(dialect string) SQLIdempotencyOption {
	return func(s *SQLIdempotencyStore) { s.dialect, s.dialectPinned = dialect, true }
}

// NewSQLIdempotencyStore returns a SQL-backed IdempotencyStore, creating its table if needed.
func NewSQLIdempotencyStore(db *sql.DB, opts ...SQLIdempotencyOption) (*SQLIdempotencyStore, error) {
	if db == nil {
		return nil, errors.New("idempotency: nil DB")
	}
	s := &SQLIdempotencyStore{
		db: db, table: "idempotency_keys", ttl: 24 * time.Hour,
		inFlightTTL: 30 * time.Second, dialect: "sqlite",
	}
	for _, opt := range opts {
		opt(s)
	}
	if !query.SafeTableName(s.table) {
		return nil, fmt.Errorf("idempotency: unsafe table name %q", s.table)
	}
	if s.dialect != "postgres" && s.dialect != "sqlite" {
		return nil, fmt.Errorf("idempotency: unsupported dialect %q (want postgres or sqlite)", s.dialect)
	}
	if !s.dialectPinned {
		pg, err := query.ProbePostgresStrict(context.Background(), db)
		if err != nil {
			return nil, fmt.Errorf("idempotency: detect dialect: %w", err)
		}
		if pg {
			s.dialect = "postgres"
		}
	}
	if err := s.ensureTable(); err != nil {
		return nil, fmt.Errorf("ensure table: %w", err)
	}
	name := datexport.ScopedName("idempotency_keys", s.table)
	datexport.Register(datexport.DataExporter{
		Name: name, Source: "idempotency", Table: s.table, PrimaryKey: "key",
		Columns: []string{"key", "fingerprint", "status", "headers", "body", "expires_at", "created_at", "principal"},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: name, Source: "idempotency", Table: s.table, Column: "principal", Mode: datexport.EraseDelete,
	})
	return s, nil
}

func (s *SQLIdempotencyStore) isPG() bool { return s.dialect == "postgres" }

func (s *SQLIdempotencyStore) rebind(q string) string {
	q = strings.Replace(q, "%T", s.table, 1)
	if !s.isPG() {
		return q
	}
	var b strings.Builder
	for i, n := 0, 1; i < len(q); i++ {
		if q[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			n++
		} else {
			b.WriteByte(q[i])
		}
	}
	return b.String()
}

func (s *SQLIdempotencyStore) ensureTable() error {
	tsType, blobType := "DATETIME", "BLOB"
	if s.isPG() {
		tsType, blobType = "TIMESTAMPTZ", "BYTEA"
	}
	if _, err := s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		key TEXT PRIMARY KEY NOT NULL, fingerprint TEXT NOT NULL, status INTEGER,
		headers TEXT, body %s, expires_at %s NOT NULL, created_at %s NOT NULL,
		principal TEXT NOT NULL DEFAULT ''
	)`, s.table, blobType, tsType, tsType)); err != nil {
		return err
	}
	if err := s.addPrincipalColumn(); err != nil {
		return fmt.Errorf("idempotency: add principal column: %w", err)
	}
	if _, err := s.db.Exec(fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (expires_at)",
		query.IndexOn(!s.isPG(), s.table+"_expires_idx", s.table))); err != nil {
		return fmt.Errorf("idempotency: create expiry index: %w", err)
	}
	return nil
}

// Begin implements IdempotencyStore.
func (s *SQLIdempotencyStore) Begin(ctx context.Context, key, fingerprint string) (*IdempotentResponse, bool, error) {
	now := time.Now().UTC()
	principal, err := s.columnPrincipal(key)
	if err != nil {
		return nil, false, err
	}
	dbKey := s.columnKey(key)
	if last := s.lastReapUnix.Load(); now.Unix()-last > 60 && s.lastReapUnix.CompareAndSwap(last, now.Unix()) {
		// best-effort: authoritative reads filter expired rows; this bounded reap only controls storage growth.
		_, _ = s.db.ExecContext(ctx, s.rebind("DELETE FROM %T WHERE expires_at <= ?"), now)
	}
	if claimed, err := s.tryClaim(ctx, dbKey, fingerprint, now, principal); err != nil || claimed {
		return nil, false, err
	}
	return s.loadOrReclaim(ctx, key, dbKey, fingerprint, now, principal)
}

func (s *SQLIdempotencyStore) tryClaim(ctx context.Context, dbKey, fp string, now time.Time, principal string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		s.rebind("INSERT INTO %T (key, fingerprint, expires_at, created_at, principal) VALUES (?,?,?,?,?) ON CONFLICT (key) DO NOTHING"),
		dbKey, fp, now.Add(s.inFlightTTL), now, principal)
	if err != nil {
		return false, err
	}
	rows, _ := res.RowsAffected()
	return rows >= 1, nil
}

func (s *SQLIdempotencyStore) loadOrReclaim(ctx context.Context, key, dbKey, fp string, now time.Time, principal string) (*IdempotentResponse, bool, error) {
	var (
		storedFP string
		status   sql.NullInt64
		headers  sql.NullString
		body     []byte
	)
	err := s.db.QueryRowContext(ctx, s.rebind("SELECT fingerprint, status, headers, body FROM %T WHERE key = ? AND expires_at > ?"), dbKey, now).
		Scan(&storedFP, &status, &headers, &body)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, s.reclaimExpired(ctx, dbKey, fp, now, principal)
	case err != nil:
		return nil, false, err
	case storedFP != fp:
		return nil, false, ErrFingerprintMismatch
	case !status.Valid:
		return nil, false, ErrInFlight
	}
	hdr := http.Header{}
	if headers.Valid && headers.String != "" {
		if err := json.Unmarshal([]byte(headers.String), &hdr); err != nil {
			return nil, false, fmt.Errorf("idempotency: stored response headers for %q are corrupt: %w", key, err)
		}
	}
	return &IdempotentResponse{Status: int(status.Int64), Header: hdr, Body: append([]byte(nil), body...)}, true, nil
}

func (s *SQLIdempotencyStore) reclaimExpired(ctx context.Context, dbKey, fp string, now time.Time, principal string) error {
	if _, err := s.db.ExecContext(ctx, s.rebind("DELETE FROM %T WHERE key = ? AND expires_at <= ?"), dbKey, now); err != nil {
		return fmt.Errorf("idempotency: delete expired claim: %w", err)
	}
	if claimed, err := s.tryClaim(ctx, dbKey, fp, now, principal); err != nil || claimed {
		return err
	}
	return ErrInFlight
}

// Finish implements IdempotencyStore.
func (s *SQLIdempotencyStore) Finish(ctx context.Context, key, fingerprint string, resp *IdempotentResponse) error {
	if resp == nil {
		_, err := s.db.ExecContext(ctx, s.rebind("DELETE FROM %T WHERE key = ? AND fingerprint = ?"), s.columnKey(key), fingerprint)
		return err
	}
	hdrJSON, err := json.Marshal(resp.Header)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		s.rebind("UPDATE %T SET status = ?, headers = ?, body = ?, expires_at = ? WHERE key = ? AND fingerprint = ?"),
		resp.Status, string(hdrJSON), resp.Body, time.Now().UTC().Add(s.ttl), s.columnKey(key), fingerprint)
	return err
}

func (s *SQLIdempotencyStore) addPrincipalColumn() error {
	if s.isPG() {
		_, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS principal TEXT NOT NULL DEFAULT ''`, s.table))
		return err
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN principal TEXT NOT NULL DEFAULT ''`, s.table)); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

func (s *SQLIdempotencyStore) columnKey(key string) string {
	if s.isPG() {
		return pgKey(key)
	}
	return key
}

var (
	errPrincipalNUL = errors.New("idempotency: principal holds a NUL byte, which a postgres TEXT column cannot store")
	errKeyNotUTF8   = errors.New("idempotency: store key is not valid UTF-8, which a postgres TEXT column cannot store")
)

func (s *SQLIdempotencyStore) columnPrincipal(key string) (string, error) {
	p := idemPrincipal(key)
	if s.isPG() {
		if strings.IndexByte(p, 0) >= 0 {
			return "", errPrincipalNUL
		}
		if !utf8.ValidString(key) {
			return "", errKeyNotUTF8
		}
	}
	return p, nil
}

func pgKey(s string) string {
	if strings.IndexByte(s, 0) < 0 && strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := range len(s) {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case 0:
			b.WriteString(`\0`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
