package auth

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// OAuthStateStore atomically records consumed nonces until their signed expiry.
// Implementations must share durable records across every replica using a state key.
type OAuthStateStore interface {
	// Consume returns false for a nonce already consumed, and never accepts one on error.
	Consume(context.Context, string, time.Time) (bool, error)
	// Used reports whether a nonce was consumed; errors must refuse the callback.
	Used(context.Context, string) (bool, error)
}

// SQLOAuthStateStore stores consumed nonce digests in SQLite or PostgreSQL.
type SQLOAuthStateStore struct {
	db        *sql.DB
	table     string
	dialect   migrate.Dialect
	inMemory  bool
	sweepMu   sync.Mutex
	lastSweep time.Time
}

// NewSQLOAuthStateStore creates the replay table (oauth_state_replays by default).
func NewSQLOAuthStateStore(db *sql.DB, table ...string) (*SQLOAuthStateStore, error) {
	name := "oauth_state_replays"
	if len(table) > 0 && table[0] != "" {
		name = table[0]
	}
	if db == nil {
		return nil, fmt.Errorf("auth: OAuth state store requires a database")
	}
	if _, err := query.SafeIdent(name); err != nil {
		return nil, fmt.Errorf("auth: OAuth state table %q: %w", name, err)
	}
	for _, segment := range strings.Split(name, ".") {
		if len(segment) > query.MaxIdentBytes {
			return nil, fmt.Errorf("auth: OAuth state table identifier exceeds %d bytes", query.MaxIdentBytes)
		}
	}
	s := &SQLOAuthStateStore{db: db, table: name}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.ensureSchema(ctx); err != nil {
		return nil, fmt.Errorf("auth: create OAuth state replay table: %w", err)
	}
	return s, nil
}

func (s *SQLOAuthStateStore) ensureSchema(ctx context.Context) error {
	dialect, err := migrate.DetectDialectStrictContext(ctx, s.db)
	if err != nil {
		return err
	}
	s.dialect = dialect
	return coremigrate.WithAdvisoryLock(ctx, s.db, dialect, func(conn *sql.Conn) error {
		if err := s.createTable(ctx, conn); err != nil || dialect != migrate.DialectSQLite {
			return err
		}
		schema, _ := foldedTableRef(s.table)
		if schema == "" {
			schema = "main"
		}
		return conn.QueryRowContext(ctx, `SELECT file = '' FROM pragma_database_list WHERE name = $1 COLLATE NOCASE`, schema).Scan(&s.inMemory)
	})
}

func (s *SQLOAuthStateStore) createTable(ctx context.Context, executor db.Executor) error {
	_, err := executor.ExecContext(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s (nonce_hash TEXT PRIMARY KEY NOT NULL, expires_at BIGINT NOT NULL)`, query.QuoteFolded(s.table)))
	if err != nil {
		return err
	}
	// IF NOT EXISTS may have found an unrelated table. Plan the real
	// insert to check its columns and conflict target without writing a nonce.
	if _, err = executor.ExecContext(ctx, "EXPLAIN "+s.insertSQL(), sha256hex(""), int64(0)); err != nil {
		return err
	}
	return s.checkReplayColumns(ctx, executor)
}

func (s *SQLOAuthStateStore) checkReplayColumns(ctx context.Context, executor db.Executor) error {
	var row *sql.Row
	if s.dialect == migrate.DialectPostgres {
		row = executor.QueryRowContext(ctx, `SELECT attname FROM pg_attribute
			WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped
			AND ((attnotnull AND NOT atthasdef AND attidentity = '' AND attname NOT IN ('nonce_hash', 'expires_at'))
			OR (attname = 'nonce_hash' AND EXISTS (
				SELECT 1 FROM pg_index WHERE indrelid = attrelid AND indisunique AND indisvalid
				AND NOT indimmediate AND indnkeyatts = 1 AND indkey[0] = attnum))) LIMIT 1`, query.QuoteFolded(s.table))
	} else {
		schema, name := foldedTableRef(s.table)
		row = executor.QueryRowContext(ctx, `SELECT name FROM pragma_table_xinfo($1, NULLIF($2, ''))
			WHERE "notnull" AND (dflt_value IS NULL OR upper(trim(dflt_value, ' ()')) = 'NULL') AND hidden = 0
			AND NOT (pk AND upper(type) = 'INTEGER' AND NOT EXISTS (
				SELECT 1 FROM pragma_index_list($1, NULLIF($2, '')) WHERE origin = 'pk'))
			AND lower(name) NOT IN ('nonce_hash', 'expires_at') LIMIT 1`, name, schema)
	}
	var column string
	if err := row.Scan(&column); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if column == "nonce_hash" {
		return fmt.Errorf("replay table has a deferrable nonce_hash key; ON CONFLICT requires immediate uniqueness")
	}
	return fmt.Errorf("replay table requires a value for column %q with no non-null default", column)
}

func (s *SQLOAuthStateStore) nowUnixExpr() string {
	if s.dialect == migrate.DialectPostgres {
		return `CAST(FLOOR(EXTRACT(EPOCH FROM clock_timestamp())) AS BIGINT)`
	}
	return `CAST(strftime('%s', 'now') AS INTEGER)`
}

func (s *SQLOAuthStateStore) insertSQL() string {
	// Check again in RETURNING, after conflict resolution: a concurrent sweep
	// can remove an expired row while PostgreSQL is waiting to insert.
	now := s.nowUnixExpr()
	return fmt.Sprintf(`INSERT INTO %s (nonce_hash, expires_at) SELECT $1, $2 WHERE $2 > %s ON CONFLICT (nonce_hash) DO NOTHING RETURNING expires_at > %s`,
		query.QuoteFolded(s.table), now, now)
}

// Consume accepts a live nonce once across processes and retains its digest until expiry.
// Both expiry enforcement and expired-row cleanup use the database clock so replica clock
// skew cannot delete a record while another replica still accepts its state token.
func (s *SQLOAuthStateStore) Consume(ctx context.Context, nonce string, expiry time.Time) (bool, error) {
	if nonce == "" {
		return false, nil
	}
	var live bool
	err := s.db.QueryRowContext(ctx, s.insertSQL(), sha256hex(nonce), expiry.Unix()).Scan(&live)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	s.sweepExpired(ctx)
	return live && time.Now().Before(expiry), nil
}

// Used reports a retained digest; expired states are rejected by the caller's signature check.
func (s *SQLOAuthStateStore) Used(ctx context.Context, nonce string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT 1 FROM %s WHERE nonce_hash = $1`,
		query.QuoteFolded(s.table)), sha256hex(nonce)).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (s *SQLOAuthStateStore) sweepExpired(ctx context.Context) {
	now := time.Now()
	s.sweepMu.Lock()
	if now.Sub(s.lastSweep) < nonceGCSweepInterval {
		s.sweepMu.Unlock()
		return
	}
	s.lastSweep = now
	s.sweepMu.Unlock()
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE expires_at <= %s`,
		query.QuoteFolded(s.table), s.nowUnixExpr())); err != nil {
		slog.Warn("auth: OAuth replay expiry cleanup failed", "err", err)
		s.sweepMu.Lock()
		s.lastSweep = time.Time{}
		s.sweepMu.Unlock()
	}
}

type oauthStateProvider interface {
	oauthStateStore() (OAuthStateStore, error)
}

func (s *EntityUserStore) oauthStateStore() (OAuthStateStore, error) {
	schema, name := foldedTableRef(s.table)
	name = query.FitIdent(name + "_oauth_state_replays")
	if schema != "" {
		name = schema + "." + name
	}
	return NewSQLOAuthStateStore(s.db, name)
}

func (p *OAuth2Plugin) initStateStore() error {
	if p.autoStore {
		p.stateStore = nil // A retry may use a different user database.
	}
	if deploy.NilPointer(p.stateStore) {
		return fmt.Errorf("auth: OAuth2Config.StateStore is a nil pointer")
	}
	if p.stateStore != nil {
		return nil
	}
	if provider, ok := p.mgr.UserStore().(oauthStateProvider); ok {
		store, err := provider.oauthStateStore()
		if err != nil {
			return err
		}
		p.stateStore = store
		return nil
	}
	cfg := p.mgr.Config()
	if !cfg.DevMode && !cfg.AllowInMemoryStores {
		return fmt.Errorf("auth: OAuth replay protection requires OAuth2Config.StateStore (auth.NewSQLOAuthStateStore), or auth.NewEntityUserStore for automatic SQL replay storage")
	}
	return nil
}

func (p *OAuth2Plugin) memoryStores() []string {
	if p.stateStore == nil {
		return []string{"OAuth state replay nonces"}
	}
	return nil
}
