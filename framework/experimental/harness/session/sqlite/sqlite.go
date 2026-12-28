package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/jsonredact"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// Store is the SQLite-backed session.Store.
type Store struct {
	db        *sql.DB
	path      string
	Redactors []Redactor // run over every event payload before AppendEvent stores it
	encMode   EncryptionMode
	encKey    []byte
	mu        sync.Mutex
}

// Redactor replaces matched substrings with redaction markers.
type Redactor interface{ Redact(text string) string }

// MemberRedactor is a Redactor that also sees the member name a JSON string value belongs to.
type MemberRedactor interface {
	Redactor
	RedactMember(key, value string) string
}

func openOwnerDB(path, dsn string) (*sql.DB, error) {
	if err := fileperm.MkdirPrivate(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := fileperm.SeedOwnerOnly(path); err != nil {
		return nil, err
	}
	return sql.Open("sqlite3", path+"?"+dsn)
}

func querySlice[T any](ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) execLocked(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.ExecContext(ctx, query, args...)
}

func (s *Store) execCount(ctx context.Context, fn func(sql.Result) (int64, error), query string, args ...any) (int64, error) {
	res, err := s.execLocked(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return fn(res)
}

func tsFormat(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func tsParse(s string) time.Time  { t, _ := time.Parse(time.RFC3339Nano, s); return t }
func inPlaceholders(n int) string { return "?" + strings.Repeat(", ?", n-1) }

// Open opens or creates the owner-only SQLite session log at path and applies the schema.
func Open(path string) (*Store, error) {
	db, err := openOwnerDB(path, "_journal=WAL&_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	if err := initStoreDB(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, path: path, Redactors: []Redactor{DefaultRedactor{}}}, nil
}

func initStoreDB(db *sql.DB) error {
	for _, step := range []struct{ label, sql string }{{"enable WAL", session.PragmaWAL}, {"apply schema", session.Schema}} {
		if _, err := db.Exec(step.sql); err != nil {
			return fmt.Errorf("sqlite: %s: %w", step.label, err)
		}
	}
	var hasSub int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('events') WHERE name = 'sub_agent'`).Scan(&hasSub); err != nil {
		return fmt.Errorf("sqlite: add events.sub_agent: %w", err)
	}
	if hasSub == 0 {
		if _, err := db.Exec(`ALTER TABLE events ADD COLUMN sub_agent TEXT`); err != nil {
			return fmt.Errorf("sqlite: add events.sub_agent: %w", err)
		}
	}
	_, err := db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at, sha256) VALUES (?, ?, ?)`,
		session.SchemaVersion, time.Now().UTC().Format(time.RFC3339), HashArgs([]byte("session-schema-v1")))
	return err
}

// AppendEvent stores one envelope after running the Redactors over its payload.
func (s *Store) AppendEvent(ctx context.Context, env control.EventEnvelope) error {
	_, err := s.execLocked(ctx, `INSERT INTO events(id, session, log_id, kind, originator, ts, payload, sub_agent) VALUES(?, ?, '', ?, ?, ?, ?, ?)`,
		env.ID, string(env.Session), env.Kind, string(env.Originator), tsFormat(env.TS), s.redactPayload(env.Payload), env.SubAgent)
	return err
}

func (s *Store) redactPayload(raw []byte) string {
	redact := func(key, text string) string {
		for _, r := range s.Redactors {
			if mr, ok := r.(MemberRedactor); ok && key != "" {
				text = mr.RedactMember(key, text)
			}
		}
		for _, r := range s.Redactors {
			text = r.Redact(text)
		}
		return text
	}
	if out, ok := jsonredact.Members(raw, redact); ok {
		return string(out)
	}
	return redact("", string(raw))
}

// EventsSince returns up to limit (default 10,000) events of sess with id > since, in id order.
func (s *Store) EventsSince(ctx context.Context, sess ids.SessionID, since uint64, limit int) ([]control.EventEnvelope, error) {
	if limit <= 0 {
		limit = 10_000
	}
	return querySlice(ctx, s.db,
		`SELECT id, kind, originator, ts, payload, COALESCE(sub_agent, '') FROM events WHERE session = ? AND id > ? ORDER BY id ASC LIMIT ?`,
		func(r *sql.Rows) (control.EventEnvelope, error) {
			var id uint64
			var kind, orig, tsStr, payload, sub string
			err := r.Scan(&id, &kind, &orig, &tsStr, &payload, &sub)
			return control.EventEnvelope{ID: id, Kind: kind, Session: sess, Originator: ids.ClientID(orig), TS: tsParse(tsStr), Payload: json.RawMessage(payload), SubAgent: sub}, err
		}, string(sess), since, limit)
}

// ListPastSessions returns one summary row per session, newest last-seen first, with the first root TurnStarted text.
func (s *Store) ListPastSessions(ctx context.Context, limit int, only []ids.SessionID) ([]session.PastSession, error) {
	stmt, args := `SELECT session, MIN(ts), MAX(ts), COUNT(*) FROM events`, []any(nil)
	if len(only) > 0 {
		stmt += ` WHERE session IN (` + inPlaceholders(len(only)) + `)`
		for _, id := range only {
			args = append(args, string(id))
		}
	}
	stmt += ` GROUP BY session ORDER BY MAX(ts) DESC`
	if limit > 0 {
		stmt += ` LIMIT ?`
		args = append(args, limit)
	}
	out, err := querySlice(ctx, s.db, stmt, func(r *sql.Rows) (session.PastSession, error) {
		var sess, firstTs, lastTs string
		var count int64
		err := r.Scan(&sess, &firstTs, &lastTs, &count)
		return session.PastSession{SessionID: ids.SessionID(sess), FirstSeenAt: tsParse(firstTs), LastSeenAt: tsParse(lastTs), EventCount: count}, err
	}, args...)
	for i := range out {
		out[i].FirstMessage = s.firstTurnMessage(ctx, out[i].SessionID)
	}
	return out, err
}

func (s *Store) firstTurnMessage(ctx context.Context, sess ids.SessionID) string {
	var payload string
	var p struct {
		Text    string `json:"text"`
		Content []struct{ Text string }
	}
	if s.db.QueryRowContext(ctx, `SELECT payload FROM events WHERE session = ? AND kind = 'TurnStarted' AND COALESCE(sub_agent, '') = '' ORDER BY id ASC LIMIT 1`,
		string(sess)).Scan(&payload) != nil || json.Unmarshal([]byte(payload), &p) != nil {
		return ""
	}
	for _, c := range p.Content {
		if p.Text == "" {
			p.Text = c.Text
		}
	}
	if len(p.Text) > 80 {
		return p.Text[:80] + "…"
	}
	return p.Text
}

// RecordToolIntent upserts an intent row; a mutating intent also checkpoints the WAL.
func (s *Store) RecordToolIntent(ctx context.Context, intent session.ToolIntent) error {
	mut := 0
	if intent.Mutating {
		mut = 1
	}
	_, err := s.execLocked(ctx, `INSERT OR REPLACE INTO tool_call_intents(call_id, log_id, tool_name, args_hash, is_mutating, started_at) VALUES(?, ?, ?, ?, ?, ?)`,
		string(intent.CallID), string(intent.LogID), intent.Tool, intent.ArgsHash, mut, tsFormat(intent.StartedAt))
	if err == nil && intent.Mutating {
		_, _ = s.execLocked(ctx, `PRAGMA wal_checkpoint(FULL)`)
	}
	return err
}

// RecordToolOutcome upserts an outcome row and checkpoints the WAL.
func (s *Store) RecordToolOutcome(ctx context.Context, outcome session.ToolOutcome) error {
	_, err := s.execLocked(ctx, `INSERT INTO tool_call_outcomes(call_id, outcome, completed_at, result_ref) VALUES(?, ?, ?, ?) ON CONFLICT(call_id) DO UPDATE SET outcome = excluded.outcome, completed_at = excluded.completed_at, result_ref = excluded.result_ref`,
		string(outcome.CallID), outcome.Outcome, tsFormat(outcome.CompletedAt), outcome.ResultRef)
	if err == nil {
		_, _ = s.execLocked(ctx, `PRAGMA wal_checkpoint(FULL)`)
	}
	return err
}

// OrphanIntents returns every intent with no outcome row, in any session.
func (s *Store) OrphanIntents(ctx context.Context, _ ids.SessionID) ([]session.ToolIntent, error) {
	return querySlice(ctx, s.db,
		`SELECT i.call_id, i.log_id, i.tool_name, i.args_hash, i.is_mutating, i.started_at FROM tool_call_intents i LEFT JOIN tool_call_outcomes o USING (call_id) WHERE o.call_id IS NULL`,
		func(r *sql.Rows) (session.ToolIntent, error) {
			var callID, logID, name, hash, ts string
			var mut int
			err := r.Scan(&callID, &logID, &name, &hash, &mut, &ts)
			return session.ToolIntent{CallID: ids.CallID(callID), LogID: ids.LogID(logID), Tool: name, ArgsHash: hash, Mutating: mut == 1, StartedAt: tsParse(ts)}, err
		})
}

// ApplyRetention replaces the payload of events older than ttl with "«ttl-expired»".
func (s *Store) ApplyRetention(ctx context.Context, ttl time.Duration) (int64, error) {
	return s.execCount(ctx, sql.Result.RowsAffected, `UPDATE events SET payload = '"«ttl-expired»"' WHERE ts < ? AND payload != '"«ttl-expired»"'`, tsFormat(time.Now().Add(-ttl)))
}

// Close closes the database.
func (s *Store) Close() error { s.mu.Lock(); defer s.mu.Unlock(); return s.db.Close() }

// HashArgs returns the SHA-256 hex of tool arguments.
func HashArgs(args []byte) string { sum := sha256.Sum256(args); return hex.EncodeToString(sum[:]) }

var secretMemberName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_(?:` + secretpat.SecretNameSuffixes + `)$`)

// DefaultRedactor replaces common secret patterns with «redacted:KIND».
type DefaultRedactor struct{}

// Redact replaces every match of the on-write secret patterns.
func (DefaultRedactor) Redact(text string) string {
	return secretpat.Redact(text, secretpat.Secrets, nil)
}

// RedactMember replaces value when key is a secret-suffixed variable name such as ZAI_API_KEY.
func (DefaultRedactor) RedactMember(key, value string) string {
	if key == "" || len(value) < 6 || !secretMemberName.MatchString(key) {
		return value
	}
	return "«redacted:secret-assignment»"
}

var (
	_ MemberRedactor = DefaultRedactor{}
	_ session.Store  = (*Store)(nil)
)

// SnapshotPath returns the path the store was opened with.
func (s *Store) SnapshotPath() string { return s.path }

// DefaultPath returns ~/.local/share/gofastr/harness/sessions.db.
func DefaultPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "gofastr", "harness", "sessions.db")
}
