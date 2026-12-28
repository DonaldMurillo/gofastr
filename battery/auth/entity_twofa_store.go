package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"golang.org/x/crypto/bcrypt"
)

// EntityTwoFAStore is a TwoFAStore in a SQLite or PostgreSQL table, the TOTP secret sealed with AES-GCM.
type EntityTwoFAStore struct {
	sqlTable
	keys        aeadKeyRing
	casTestHook func()
}

// EntityTwoFAStoreConfig tunes the SQL-backed 2FA store.
type EntityTwoFAStoreConfig struct {
	// EncryptionKey seals the TOTP secret; required. Rows stored as plaintext before sealing still read.
	EncryptionKey []byte

	// PreviousEncryptionKeys open rows sealed under rotated-away keys; a read re-seals them under EncryptionKey.
	PreviousEncryptionKeys [][]byte
}

// NewEntityTwoFAStore creates a TwoFAStore backed by a database table.
func NewEntityTwoFAStore(db *sql.DB, table string, cfg EntityTwoFAStoreConfig) (*EntityTwoFAStore, error) {
	query.MustIdent(table)
	if len(cfg.EncryptionKey) == 0 {
		return nil, errors.New("auth: entity 2FA store: EncryptionKey is required (32 random bytes from a secret manager); the TOTP seed is stored sealed, never plaintext")
	}
	keys, err := newAEADKeyRing(cfg.EncryptionKey, cfg.PreviousEncryptionKeys)
	if err != nil {
		return nil, fmt.Errorf("auth: entity 2FA store: %w", err)
	}
	return &EntityTwoFAStore{sqlTable: sqlTable{db: db, table: table}, keys: keys}, nil
}

func (s *EntityTwoFAStore) openSecret(stored string) (plain string, viaPrevious bool, err error) {
	if pt, prev, ok := s.keys.open(stored); ok {
		return pt, prev, nil
	}
	if isLegacyPlaintextSeed(stored) {
		return stored, false, nil
	}
	return "", false, fmt.Errorf("auth: entity 2FA store: secret ciphertext failed to open (wrong EncryptionKey?)")
}

func isLegacyPlaintextSeed(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'A' && r <= 'Z') || (r >= '2' && r <= '7')) {
			return false
		}
	}
	return true
}

// EnsureSchema creates the table and adds columns an older table lacks.
func (s *EntityTwoFAStore) EnsureSchema(ctx context.Context) error {
	if err := s.refuseCaseKept(ctx); err != nil {
		return err
	}
	boolType, boolFalse := s.boolColumnSQL()
	stmt := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s (user_id TEXT PRIMARY KEY NOT NULL, enabled %s NOT NULL DEFAULT %s, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified %s NOT NULL DEFAULT %s, last_used_step BIGINT NOT NULL DEFAULT 0, version BIGINT NOT NULL DEFAULT 0)",
		query.QuoteFolded(s.table), boolType, boolFalse, boolType, boolFalse,
	)
	if _, err := s.db.ExecContext(ctx, stmt); err != nil {
		return err
	}
	if err := ensurePostgresBoolColumns(ctx, s.db, s.sqlDialect(), s.table, "enabled", "verified"); err != nil {
		return err
	}
	for _, col := range []string{"version", "last_used_step"} {
		if err := s.addColumnIfMissing(ctx, col, "BIGINT NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	return nil
}

func addColumnIfMissing(ctx context.Context, db *sql.DB, d migrate.Dialect, table, col, typ string) error {
	if d == migrate.DialectPostgres {
		_, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s %s",
			query.QuoteFolded(table), query.QuoteFolded(col), typ))
		return err
	}
	has, err := sqliteTableHasColumn(ctx, db, table, col)
	if err != nil || has {
		return err
	}
	return addColumnAfterCheck(ctx, db, table, col, typ)
}

func addColumnAfterCheck(ctx context.Context, db *sql.DB, table, col, typ string) error {
	_, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s",
		query.QuoteFolded(table), query.QuoteFolded(col), typ))
	if err != nil {
		if has, herr := sqliteTableHasColumn(ctx, db, table, col); herr == nil && has {
			return nil
		}
	}
	return err
}

func sqliteTableHasColumn(ctx context.Context, db *sql.DB, table, col string) (bool, error) {
	rows, err := db.QueryContext(ctx, query.SQLitePragma("table_info", query.QuoteFolded(table)))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if query.QuoteFolded(name) == query.QuoteFolded(col) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// GetTwoFA returns the user's state, or nil when not enrolled.
func (s *EntityTwoFAStore) GetTwoFA(ctx context.Context, userID string) (*TwoFAState, error) {
	return s.getWithVersion(ctx, userID, nil, nil)
}

func (s *EntityTwoFAStore) getWithVersion(ctx context.Context, userID string, version *int64, codesRaw *string) (*TwoFAState, error) {
	q := s.qTable("SELECT enabled, secret, backup_codes, verified, last_used_step, version FROM %s WHERE user_id = $1")
	var enabled, verified bool
	var secret, codesJSON string
	var lastUsedStep, ver int64
	err := s.db.QueryRowContext(ctx, q, userID).Scan(&enabled, &secret, &codesJSON, &verified, &lastUsedStep, &ver)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if version != nil {
		*version = ver
	}
	if codesRaw != nil {
		*codesRaw = codesJSON
	}
	var codes []string
	if err := json.Unmarshal([]byte(codesJSON), &codes); err != nil {
		return nil, fmt.Errorf("auth: EntityTwoFAStore: corrupt backup_codes row for user %s: %w", userID, err)
	}
	plain, viaPrevious, err := s.openSecret(secret)
	if err != nil {
		return nil, err
	}
	if viaPrevious {
		s.resealUnderCurrentKey(ctx, userID, plain, ver, codesJSON, enabled, verified, lastUsedStep)
	}
	return &TwoFAState{
		Enabled: enabled, Secret: plain, BackupCodes: codes, Verified: verified, LastUsedStep: uint64(lastUsedStep),
	}, nil
}

func (s *EntityTwoFAStore) resealUnderCurrentKey(ctx context.Context, userID, plain string, ver int64, codesJSON string, enabled, verified bool, lastUsedStep int64) {
	sealed, err := s.keys.seal(plain)
	if err != nil {
		slog.Warn("2FA rotation drain: re-seal failed",
			"store", "entity_twofa", "user_hash", hashedIdentifier(userID), "err", err)
		return
	}
	q := s.qTable("UPDATE %s SET secret = $1 WHERE user_id = $2 AND version = $3 AND backup_codes = $4 AND enabled = $5 AND verified = $6 AND last_used_step = $7")
	wrote, err := s.execOne(ctx, q, sealed, userID, ver, codesJSON, enabled, verified, lastUsedStep)
	if err != nil {
		slog.Warn("2FA rotation drain: re-seal write failed",
			"store", "entity_twofa", "user_hash", hashedIdentifier(userID), "err", err)
		return
	}
	if wrote {
		slog.Info("2FA rotation drain: row re-sealed under current key",
			"store", "entity_twofa", "user_hash", hashedIdentifier(userID))
	}
}

func (s *EntityTwoFAStore) encodeState(state *TwoFAState) (secret, codesJSON string, err error) {
	codes := state.BackupCodes
	if codes == nil {
		codes = []string{}
	}
	b, err := json.Marshal(codes)
	if err != nil {
		return "", "", err
	}
	secret, err = s.keys.seal(state.Secret)
	if err != nil {
		return "", "", err
	}
	return secret, string(b), nil
}

// SetTwoFA upserts the state; nil deletes it.
func (s *EntityTwoFAStore) SetTwoFA(ctx context.Context, userID string, state *TwoFAState) error {
	if state == nil {
		return s.DeleteTwoFA(ctx, userID)
	}
	secret, codesJSON, err := s.encodeState(state)
	if err != nil {
		return err
	}
	start, err := freshTwoFAVersion()
	if err != nil {
		return err
	}
	tbl := s.quoted()
	q := fmt.Sprintf("INSERT INTO %s (user_id, enabled, secret, backup_codes, verified, last_used_step, version) VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (user_id) DO UPDATE SET enabled = excluded.enabled, secret = excluded.secret, backup_codes = excluded.backup_codes, verified = excluded.verified, last_used_step = excluded.last_used_step, version = %s.version + 1", tbl, tbl)
	_, err = s.db.ExecContext(ctx, q, userID, state.Enabled, secret, codesJSON, state.Verified, int64(state.LastUsedStep), start)
	return err
}

func freshTwoFAVersion() (int64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return int64(binary.BigEndian.Uint64(b[:])>>2) | 1, nil
}

// CompareAndSwapTwoFA implements TwoFAStateSwapper with a predicate on the version and every compared column.
func (s *EntityTwoFAStore) CompareAndSwapTwoFA(ctx context.Context, userID string, expect, next *TwoFAState) (bool, error) {
	if expect == nil {
		return s.casInsertTwoFA(ctx, userID, next)
	}
	var version int64
	var rawCodes string
	cur, err := s.getWithVersion(ctx, userID, &version, &rawCodes)
	if err != nil || cur == nil || !twoFAStateEqual(cur, expect) {
		return false, err
	}
	if s.casTestHook != nil {
		s.casTestHook()
	}
	if next == nil {
		q := s.qTable("DELETE FROM %s WHERE user_id = $1 AND version = $2 AND backup_codes = $3 AND enabled = $4 AND verified = $5 AND last_used_step = $6")
		return s.execOne(ctx, q, userID, version, rawCodes, expect.Enabled, expect.Verified, int64(expect.LastUsedStep))
	}
	secret, codesJSON, err := s.encodeState(next)
	if err != nil {
		return false, err
	}
	q := s.qTable("UPDATE %s SET enabled = $1, secret = $2, backup_codes = $3, verified = $4, last_used_step = $5, version = version + 1 WHERE user_id = $6 AND version = $7 AND backup_codes = $8 AND enabled = $9 AND verified = $10 AND last_used_step = $11")
	return s.execOne(ctx, q, next.Enabled, secret, codesJSON, next.Verified, int64(next.LastUsedStep), userID, version, rawCodes, expect.Enabled, expect.Verified, int64(expect.LastUsedStep))
}

func (s *EntityTwoFAStore) casInsertTwoFA(ctx context.Context, userID string, next *TwoFAState) (bool, error) {
	if next == nil {
		return true, nil
	}
	secret, codesJSON, err := s.encodeState(next)
	if err != nil {
		return false, err
	}
	start, err := freshTwoFAVersion()
	if err != nil {
		return false, err
	}
	tbl := s.quoted()
	q := fmt.Sprintf("INSERT INTO %s (user_id, enabled, secret, backup_codes, verified, last_used_step, version) SELECT $1, $2, $3, $4, $5, $6, $7 WHERE NOT EXISTS (SELECT 1 FROM %s WHERE user_id = $1)", tbl, tbl)
	return s.execOne(ctx, q, userID, next.Enabled, secret, codesJSON, next.Verified, int64(next.LastUsedStep), start)
}

// DeleteTwoFA removes the state; an absent row is not an error.
func (s *EntityTwoFAStore) DeleteTwoFA(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, s.qTable("DELETE FROM %s WHERE user_id = $1"), userID)
	return err
}

func matchBackupCodeIndex(hashes []string, code string) int {
	for i, hashed := range hashes {
		if bcrypt.CompareHashAndPassword([]byte(hashed), []byte(code)) == nil {
			return i
		}
	}
	return -1
}

// ConsumeBackupCode removes one matching backup code with a compare-and-swap, so concurrent replicas spend a code once.
func (s *EntityTwoFAStore) ConsumeBackupCode(ctx context.Context, userID string, code string) (bool, error) {
	maxRounds := 8
	for round := 0; round < maxRounds; round++ {
		done, consumed, count, err := s.consumeBackupCodeRound(ctx, userID, code)
		if done || err != nil {
			return consumed, err
		}
		if round == 0 {
			maxRounds = count + 2
		}
	}
	return false, nil
}

func (s *EntityTwoFAStore) consumeBackupCodeRound(ctx context.Context, userID, code string) (done, consumed bool, count int, err error) {
	var version int64
	var rawCodes string
	state, err := s.getWithVersion(ctx, userID, &version, &rawCodes)
	if err != nil || state == nil || len(state.BackupCodes) == 0 {
		return true, false, 0, err
	}
	if s.casTestHook != nil {
		s.casTestHook()
	}
	matched := matchBackupCodeIndex(state.BackupCodes, code)
	if matched == -1 {
		return true, false, len(state.BackupCodes), nil
	}
	remaining := append(append([]string{}, state.BackupCodes[:matched]...), state.BackupCodes[matched+1:]...)
	newJSON, err := json.Marshal(remaining)
	if err != nil {
		return true, false, len(state.BackupCodes), err
	}
	wrote, err := s.execOne(ctx, s.qTable("UPDATE %s SET backup_codes = $1, version = version + 1 WHERE user_id = $2 AND version = $3 AND backup_codes = $4"),
		string(newJSON), userID, version, rawCodes)
	return wrote || err != nil, wrote, len(state.BackupCodes), err
}

// TwoFAEntityFields returns the 2FA table's fields for the entity system, the secret and codes hidden.
func TwoFAEntityFields() []schema.Field {
	return []schema.Field{
		{Name: "user_id", Type: schema.String, Required: true, Unique: true},
		{Name: "enabled", Type: schema.Bool, Default: "false"},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "backup_codes", Type: schema.Text, Hidden: true},
		{Name: "verified", Type: schema.Bool, Default: "false"},
		{Name: "version", Type: schema.Int, RawType: "BIGINT", Default: 0, ReadOnly: true, Hidden: true},
	}
}
