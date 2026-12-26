package webhook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/db/sqlbusy"
)

// SQLStore is a SQL-backed Store over a subscribers and a deliveries table, on
// SQLite or Postgres.
type SQLStore struct {
	storeClock
	db       *sql.DB
	subTable string
	delTable string
	dialect  string
	codec    SecretCodec
	// addScope asks for the owner and tenant columns; scoped records that
	// the table has them, whoever added them.
	addScope bool
	scoped   bool
}

// SQLOption configures SQLStore.
type SQLOption func(*SQLStore)

// WithSQLSubscribersTable overrides the default "webhook_subscribers" table name.
func WithSQLSubscribersTable(name string) SQLOption {
	return func(s *SQLStore) { s.subTable = name }
}

// WithSQLDeliveriesTable overrides the default "webhook_deliveries" table name.
func WithSQLDeliveriesTable(name string) SQLOption {
	return func(s *SQLStore) { s.delTable = name }
}

// WithSQLSecretCodec installs the SecretCodec that seals subscriber secrets
// and credentials.
func WithSQLSecretCodec(c SecretCodec) SQLOption {
	return func(s *SQLStore) {
		if c != nil {
			s.codec = c
		}
	}
}

// WithSQLScoping adds the subscriber owner and tenant columns Options.Scoped
// needs. A table that already has them is read scoped with or without it.
func WithSQLScoping() SQLOption {
	return func(s *SQLStore) { s.addScope = true }
}

// WithSQLAllowPlaintext opts into plaintext secret storage; without it or a
// codec NewSQLStore errors.
func WithSQLAllowPlaintext() SQLOption {
	return func(s *SQLStore) {
		s.codec = NoopSecretCodec{}
	}
}

// NewSQLStore constructs a SQLStore and ensures both tables exist.
func NewSQLStore(db *sql.DB, opts ...SQLOption) (*SQLStore, error) {
	if db == nil {
		return nil, errors.New("webhook: nil DB")
	}
	s := &SQLStore{
		db:       db,
		subTable: "webhook_subscribers",
		delTable: "webhook_deliveries",
		dialect:  "sqlite",
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.codec == nil {
		return nil, errors.New("webhook: NewSQLStore requires WithSQLSecretCodec(...) or WithSQLAllowPlaintext(): refusing to silently store subscriber secrets in cleartext")
	}
	if !query.SafeTableName(s.subTable) || !query.SafeTableName(s.delTable) {
		return nil, errors.New("webhook: unsafe table name")
	}
	pg, err := query.ProbePostgresStrict(context.Background(), db)
	if err != nil {
		return nil, fmt.Errorf("webhook: detect dialect: %w", err)
	}
	if pg {
		s.dialect = "postgres"
	}
	if err := s.ensureTables(); err != nil {
		return nil, fmt.Errorf("ensure tables: %w", err)
	}
	scoped, err := hasScopeColumns(context.Background(), s.db, s.subTable)
	if err != nil {
		return nil, fmt.Errorf("probe scope columns: %w", err)
	}
	s.scoped = scoped
	registerDeliveries(s.delTable)
	if s.scoped {
		s.registerSubscribers()
	}
	return s, nil
}

// hasScopeColumns reports whether table has the owner and tenant columns.
// Only an undefined-column answer means it has not: any other error is
// returned, so a failing probe never reads a scoped table as global.
func hasScopeColumns(ctx context.Context, db *sql.DB, table string) (bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT owner, tenant FROM %s WHERE 1 = 0", table))
	if err != nil {
		if undefinedColumn(err) {
			return false, nil
		}
		return false, err
	}
	return true, rows.Close()
}

func undefinedColumn(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState() == "42703"
	}
	return strings.Contains(err.Error(), "no such column")
}

// ScopingEnabled implements ScopedStore.
func (s *SQLStore) ScopingEnabled() bool { return s.scoped }

func (s *SQLStore) ensureTables() error {
	ts, blob := "DATETIME", "BLOB"
	if s.dialect == "postgres" {
		ts, blob = "TIMESTAMPTZ", "BYTEA"
	}
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id      TEXT PRIMARY KEY NOT NULL,
			url     TEXT NOT NULL,
			secret  TEXT NOT NULL,
			events  TEXT NOT NULL,
			active  INTEGER NOT NULL,
			created %s NOT NULL,
			auth    TEXT NOT NULL DEFAULT ''
		)`, s.subTable, ts),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id              TEXT PRIMARY KEY NOT NULL,
			subscriber_id   TEXT NOT NULL,
			event           TEXT NOT NULL,
			payload         %s NOT NULL,
			attempts        INTEGER NOT NULL,
			status          TEXT NOT NULL,
			last_error      TEXT NOT NULL,
			next_attempt_at %s,
			created_at      %s NOT NULL,
			updated_at      %s NOT NULL,
			owner           TEXT NOT NULL DEFAULT '',
			response_status INTEGER NOT NULL DEFAULT 0,
			response_body   TEXT NOT NULL DEFAULT ''
		)`, s.delTable, blob, ts, ts, ts),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (status, next_attempt_at)",
			query.IndexOn(s.dialect == "sqlite", s.delTable+"_due_idx", s.delTable)),
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	if err := addColumns(s.db, s.dialect, s.delTable,
		"owner TEXT NOT NULL DEFAULT ''",
		"response_status INTEGER NOT NULL DEFAULT 0",
		"response_body TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumns(s.db, s.dialect, s.subTable,
		"auth TEXT NOT NULL DEFAULT ''",
		"previous_secret TEXT NOT NULL DEFAULT ''",
		"previous_until "+ts,
		"consecutive_failures INTEGER NOT NULL DEFAULT 0",
		"revision INTEGER NOT NULL DEFAULT 1",
		"created_by TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.liftZeroRevisions(context.Background()); err != nil {
		return err
	}
	if s.addScope {
		if err := addColumns(s.db, s.dialect, s.subTable, "owner TEXT NOT NULL DEFAULT ''", "tenant TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if _, err := s.db.Exec(fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s (owner, tenant)",
			query.IndexOn(s.dialect == "sqlite", s.subTable+"_scope_idx", s.subTable))); err != nil {
			return err
		}
	}
	if s.dialect == "postgres" {
		return nil
	}
	return normalizeSQLiteTimes(s.db, s.delTable, "next_attempt_at", "created_at", "updated_at")
}

func normalizeSQLiteTimes(db *sql.DB, table string, columns ...string) error {
	layout := query.ProbeSQLiteBindLayout(context.Background(), db)
	reads := []string{"id"}
	stored := make([]query.StoredTime, len(columns))
	var id string
	dest := []any{&id}
	for i, column := range columns {
		reads = append(reads, "CAST("+column+" AS TEXT)")
		stored[i].Col = column
		dest = append(dest, &stored[i].Raw)
	}
	rows, err := db.Query(fmt.Sprintf("SELECT %s FROM %s", strings.Join(reads, ", "), table))
	if err != nil {
		return err
	}
	type rewrite struct {
		id  string
		fix query.TimeFix
	}
	var todo []rewrite
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return err
		}
		fixes, err := query.SQLiteTimeFixes(layout, stored)
		if err != nil {
			rows.Close()
			return fmt.Errorf("normalize times in %s: %w", table, err)
		}
		for _, fix := range fixes {
			todo = append(todo, rewrite{id, fix})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, change := range todo {
		if err := rewriteSQLiteTime(db, table, change.id, change.fix); err != nil {
			return err
		}
	}
	return nil
}

func rewriteSQLiteTime(db *sql.DB, table, id string, fix query.TimeFix) error {
	_, err := db.Exec(fmt.Sprintf(`UPDATE %[1]s SET %[2]s = ? WHERE id = ? AND CAST(%[2]s AS TEXT) = ?`,
		table, fix.Col), fix.At, id, fix.Read)
	return err
}

func (s *SQLStore) liftZeroRevisions(ctx context.Context) error {
	if s.dialect == "postgres" {
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN revision SET DEFAULT 1", s.subTable)); err != nil {
			return err
		}
	}
	var zeros bool
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT EXISTS (SELECT 1 FROM %s WHERE revision = 0)", s.subTable)).Scan(&zeros); err != nil || !zeros {
		return err
	}
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET revision = 1 WHERE revision = 0", s.subTable))
		return err
	})
}

func addColumns(db *sql.DB, dialect, table string, defs ...string) error {
	for _, def := range defs {
		if err := addColumn(db, dialect, table, def); err != nil {
			return err
		}
	}
	return nil
}

func addColumn(db *sql.DB, dialect, table, def string) error {
	if dialect == "postgres" {
		_, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s`, table, def))
		return err
	}
	_, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s`, table, def))
	if err != nil && strings.Contains(err.Error(), "duplicate column") {
		return nil
	}
	return err
}

func registerDeliveries(table string) {
	datexport.Register(datexport.DataExporter{
		Name: datexport.ScopedName("webhook_deliveries", table), Source: "webhook", Table: table, PrimaryKey: "id",
		Columns: []string{"id", "subscriber_id", "event", "payload", "attempts", "status",
			"last_error", "next_attempt_at", "created_at", "updated_at", "owner", "response_status", "response_body"},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: datexport.ScopedName("webhook_deliveries", table), Source: "webhook", Table: table, Column: "owner",
		Mode: datexport.EraseDelete,
	})
}

// registerSubscribers exports every subscriber column, the secret and the
// credential as the codec sealed them, so ImportData restores a working row.
func (s *SQLStore) registerSubscribers() {
	table := s.subTable
	datexport.Register(datexport.DataExporter{
		Name: datexport.ScopedName("webhook_subscribers", table), Source: "webhook", Table: table, PrimaryKey: "id",
		Columns: strings.Split(s.subColumns(), ", "),
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: datexport.ScopedName("webhook_subscribers", table), Source: "webhook", Table: table, Column: "owner",
		Mode: datexport.EraseDelete,
	})
}

// AddSubscriber upserts sub; on a scoped table an id another scope holds is
// ErrScopeChange and nothing is written.
func (s *SQLStore) AddSubscriber(ctx context.Context, sub Subscriber) error {
	_, err := s.addSubscriber(ctx, sub)
	return err
}

type preparedSubRow struct {
	events        string
	active        int
	encSecret     string
	encAuth       string
	encPrevious   string
	previousUntil any
}

type sqlRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *SQLStore) prepareSubRow(sub Subscriber) (preparedSubRow, error) {
	events, err := json.Marshal(sub.Events)
	if err != nil {
		return preparedSubRow{}, err
	}
	active := 0
	if sub.Active {
		active = 1
	}
	encSecret, err := s.codec.Encode(sub.Secret)
	if err != nil {
		return preparedSubRow{}, fmt.Errorf("webhook: encode secret: %w", err)
	}
	encAuth, err := s.encodeAuth(sub.Auth)
	if err != nil {
		return preparedSubRow{}, err
	}
	encPrevious, previousUntil := "", any(nil)
	if sub.PreviousSecret != "" {
		if encPrevious, err = s.codec.Encode(sub.PreviousSecret); err != nil {
			return preparedSubRow{}, fmt.Errorf("webhook: encode previous secret: %w", err)
		}
		previousUntil = sub.PreviousSecretUntil.UTC()
	}
	return preparedSubRow{
		events:        string(events),
		active:        active,
		encSecret:     encSecret,
		encAuth:       encAuth,
		encPrevious:   encPrevious,
		previousUntil: previousUntil,
	}, nil
}

func (s *SQLStore) subUpsertArgs(sub Subscriber, row preparedSubRow) []any {
	args := []any{sub.ID, sub.URL, row.encSecret, row.events, row.active, sub.Created, row.encAuth,
		row.encPrevious, row.previousUntil, sub.ConsecutiveFailures, 1, sub.CreatedBy}
	if s.scoped {
		args = append(args, sub.Owner, sub.Tenant)
	}
	return args
}

func (s *SQLStore) addSubscriber(ctx context.Context, sub Subscriber) (Subscriber, error) {
	if !s.scoped && !sub.Scope().IsGlobal() {
		return Subscriber{}, errScopingOff
	}
	row, err := s.prepareSubRow(sub)
	if err != nil {
		return Subscriber{}, err
	}
	if sub.Revision != 0 {
		return s.updateSubscriberAtOn(ctx, s.db, sub, row)
	}
	err = s.db.QueryRowContext(ctx, s.subUpsert(), s.subUpsertArgs(sub, row)...).Scan(&sub.Created, &sub.CreatedBy, &sub.Revision)
	if errors.Is(err, sql.ErrNoRows) && s.scoped {
		return Subscriber{}, ErrScopeChange
	}
	return sub, err
}

// AddSubscriberCapped atomically upserts sub, returning ErrScopeLimit when it
// is new and sub.Scope() already holds limit subscribers.
func (s *SQLStore) AddSubscriberCapped(ctx context.Context, sub Subscriber, limit int) (Subscriber, error) {
	if limit <= 0 {
		return s.addSubscriber(ctx, sub)
	}
	if !s.scoped {
		return Subscriber{}, errScopingOff
	}
	row, err := s.prepareSubRow(sub)
	if err != nil {
		return Subscriber{}, err
	}
	if s.dialect == "postgres" {
		return s.addSubscriberCappedPostgres(ctx, sub, row, limit)
	}
	return s.addSubscriberCappedSQLite(ctx, sub, row, limit)
}

func (s *SQLStore) addSubscriberCappedPostgres(ctx context.Context, sub Subscriber, row preparedSubRow, limit int) (Subscriber, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Subscriber{}, err
	}
	defer func() { _ = tx.Rollback() }()
	lockKey := "gofastr webhook cap:" + s.subTable + ":" + sub.Owner + ":" + sub.Tenant
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
		return Subscriber{}, err
	}
	out, err := s.upsertWithinCap(ctx, tx, sub, row, limit)
	if err != nil {
		return Subscriber{}, err
	}
	if err := tx.Commit(); err != nil {
		return Subscriber{}, err
	}
	return out, nil
}

func (s *SQLStore) addSubscriberCappedSQLite(ctx context.Context, sub Subscriber, row preparedSubRow, limit int) (Subscriber, error) {
	var out Subscriber
	err := sqlbusy.Retry(ctx, func(ctx context.Context) error {
		return withSQLiteImmediate(ctx, s.db, "capped subscribe", func(conn *sql.Conn) error {
			var err error
			out, err = s.upsertWithinCap(ctx, conn, sub, row, limit)
			return err
		})
	})
	return out, err
}

func (s *SQLStore) upsertWithinCap(ctx context.Context, q sqlRowQuerier, sub Subscriber, row preparedSubRow, limit int) (Subscriber, error) {
	if sub.Revision != 0 {
		return s.updateSubscriberAtOn(ctx, q, sub, row)
	}
	countQ := fmt.Sprintf("SELECT COUNT(*), COALESCE(MAX(CASE WHEN id = %s THEN 1 ELSE 0 END), 0) FROM %s WHERE owner = %s AND tenant = %s",
		s.placeholder(1), s.subTable, s.placeholder(2), s.placeholder(3))
	var count, held int
	if err := q.QueryRowContext(ctx, countQ, sub.ID, sub.Owner, sub.Tenant).Scan(&count, &held); err != nil {
		return Subscriber{}, err
	}
	if held == 0 && count >= limit {
		return Subscriber{}, ErrScopeLimit
	}
	err := q.QueryRowContext(ctx, s.subUpsert(), s.subUpsertArgs(sub, row)...).Scan(&sub.Created, &sub.CreatedBy, &sub.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Subscriber{}, ErrScopeChange
	}
	return sub, err
}

// updateSubscriberAtOn writes sub on q only where the stored row is still at
// sub.Revision and in sub's scope: ErrScopeChange when another scope holds
// the id, ErrConflict when the row moved on or is gone.
func (s *SQLStore) updateSubscriberAtOn(ctx context.Context, q sqlRowQuerier, sub Subscriber, row preparedSubRow) (Subscriber, error) {
	where := fmt.Sprintf("id = %s AND revision = %s", s.placeholder(10), s.placeholder(11))
	args := []any{sub.URL, row.encSecret, row.events, row.active, row.encAuth, row.encPrevious, row.previousUntil,
		sub.ConsecutiveFailures, sub.Revision + 1, sub.ID, sub.Revision}
	if s.scoped {
		where += fmt.Sprintf(" AND owner = %s AND tenant = %s", s.placeholder(12), s.placeholder(13))
		args = append(args, sub.Owner, sub.Tenant)
	}
	err := q.QueryRowContext(ctx, fmt.Sprintf(`UPDATE %s SET url = %s, secret = %s, events = %s, active = %s,
		auth = %s, previous_secret = %s, previous_until = %s, consecutive_failures = %s, revision = %s WHERE %s
		RETURNING created, created_by, revision`, s.subTable,
		s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4), s.placeholder(5),
		s.placeholder(6), s.placeholder(7), s.placeholder(8), s.placeholder(9), where), args...).Scan(&sub.Created, &sub.CreatedBy, &sub.Revision)
	if !errors.Is(err, sql.ErrNoRows) {
		return sub, err
	}
	if s.scoped {
		var owner, tenant string
		err := q.QueryRowContext(ctx, fmt.Sprintf("SELECT owner, tenant FROM %s WHERE id = %s",
			s.subTable, s.placeholder(1)), sub.ID).Scan(&owner, &tenant)
		if err == nil && (owner != sub.Owner || tenant != sub.Tenant) {
			return Subscriber{}, ErrScopeChange
		}
	}
	return Subscriber{}, ErrConflict
}

func (s *SQLStore) subColumns() string {
	if s.scoped {
		return "id, url, secret, events, active, created, auth, previous_secret, previous_until, consecutive_failures, revision, created_by, owner, tenant"
	}
	return "id, url, secret, events, active, created, auth, previous_secret, previous_until, consecutive_failures, revision, created_by"
}

func (s *SQLStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	row := s.db.QueryRowContext(ctx,
		fmt.Sprintf("SELECT %s FROM %s WHERE id = %s", s.subColumns(), s.subTable, s.placeholder(1)),
		id,
	)
	sub, sealedAuth, err := scanSubscriber(row, s.scoped)
	if err != nil || sub == nil {
		return sub, err
	}
	if err := s.openSubscriber(sub, sealedAuth); err != nil {
		return nil, err
	}
	return sub, nil
}

func (s *SQLStore) ListSubscribers(ctx context.Context) ([]Subscriber, error) {
	return s.querySubscribers(ctx, "")
}

// SubscribersAdmitting implements ScopedStore with the predicate Scope.Admits
// states, rendered in SQL.
func (s *SQLStore) SubscribersAdmitting(ctx context.Context, ev Scope) ([]Subscriber, error) {
	if !s.scoped {
		return nil, errScopingOff
	}
	return s.querySubscribers(ctx, fmt.Sprintf(`WHERE (owner = '' AND tenant = '')
		OR (owner = '' AND tenant <> '' AND tenant = %s)
		OR (owner <> '' AND owner = %s AND tenant = %s)`,
		s.placeholder(1), s.placeholder(2), s.placeholder(3)), ev.Tenant, ev.Owner, ev.Tenant)
}

// SubscribersIn implements ScopedStore.
func (s *SQLStore) SubscribersIn(ctx context.Context, sc Scope) ([]Subscriber, error) {
	if !s.scoped {
		return nil, errScopingOff
	}
	return s.querySubscribers(ctx, fmt.Sprintf("WHERE owner = %s AND tenant = %s",
		s.placeholder(1), s.placeholder(2)), sc.Owner, sc.Tenant)
}

// GetDelivery implements ScopedStore.
func (s *SQLStore) GetDelivery(ctx context.Context, id string) (*Delivery, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE id = %s",
		deliveryColumns, s.delTable, s.placeholder(1)), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ds, err := scanDeliveries(rows)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	return &ds[0], nil
}

func (s *SQLStore) querySubscribers(ctx context.Context, where string, args ...any) ([]Subscriber, error) {
	rows, err := s.db.QueryContext(ctx,
		fmt.Sprintf("SELECT %s FROM %s %s ORDER BY id", s.subColumns(), s.subTable, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Subscriber
	for rows.Next() {
		sub, sealedAuth, err := scanSubscriber(rows, s.scoped)
		if err != nil {
			return nil, err
		}
		if sub == nil {
			continue
		}
		if err := s.openSubscriber(sub, sealedAuth); err != nil {
			return nil, fmt.Errorf("webhook: subscriber %q: %w", sub.ID, err)
		}
		out = append(out, *sub)
	}
	return out, rows.Err()
}

func (s *SQLStore) openSubscriber(sub *Subscriber, sealedAuth string) error {
	plain, err := s.codec.Decode(sub.Secret)
	if err != nil {
		return fmt.Errorf("webhook: decode secret: %w", err)
	}
	sub.Secret = plain
	dropEndedOverlap(sub, s.now())
	if sub.PreviousSecret != "" {
		if sub.PreviousSecret, err = s.codec.Decode(sub.PreviousSecret); err != nil {
			return fmt.Errorf("webhook: decode previous secret: %w", err)
		}
	}
	if sealedAuth == "" {
		return nil
	}
	plainAuth, err := s.codec.Decode(sealedAuth)
	if err != nil {
		return fmt.Errorf("webhook: decode auth: %w", err)
	}
	sub.Auth, err = decodeAuth(plainAuth)
	return err
}

func (s *SQLStore) encodeAuth(a Auth) (string, error) {
	plain, err := encodeAuth(a)
	if err != nil || plain == "" {
		return "", err
	}
	enc, err := s.codec.Encode(plain)
	if err != nil {
		return "", fmt.Errorf("webhook: encode auth: %w", err)
	}
	return enc, nil
}

func (s *SQLStore) DeleteSubscriber(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		fmt.Sprintf("DELETE FROM %s WHERE id = %s", s.subTable, s.placeholder(1)),
		id,
	)
	return err
}

func (s *SQLStore) AddDelivery(ctx context.Context, d Delivery) error {
	var nextAt any
	if !d.NextAttemptAt.IsZero() {
		nextAt = d.NextAttemptAt.UTC()
	}
	_, err := s.db.ExecContext(ctx, s.deliveryInsert(),
		d.ID, d.SubscriberID, d.Event, d.Payload, d.Attempts,
		string(d.Status), d.LastError, nextAt, d.CreatedAt.UTC(), d.UpdatedAt.UTC(), d.Owner,
		d.ResponseStatus, d.ResponseBody,
	)
	return err
}

// UpdateDelivery persists a delivery's post-attempt state, never writing
// attempts, fenced against a stale settle.
func (s *SQLStore) UpdateDelivery(ctx context.Context, d Delivery) error {
	_, err := s.UpdateDeliveryApplied(ctx, d)
	return err
}

// UpdateDeliveryApplied implements FailureCounter.
func (s *SQLStore) UpdateDeliveryApplied(ctx context.Context, d Delivery) (bool, error) {
	var nextAt any
	if !d.NextAttemptAt.IsZero() {
		nextAt = d.NextAttemptAt.UTC()
	}
	q := s.deliveryUpdate(d.unclaimedAttempt)
	args := []any{string(d.Status), d.LastError, nextAt, d.UpdatedAt.UTC(), d.ResponseStatus, d.ResponseBody, d.ID}
	if fence := settleFence(d.Status); len(fence) > 0 {
		marks := make([]string, len(fence))
		for i, st := range fence {
			marks[i] = s.placeholder(len(args) + 1)
			args = append(args, string(st))
		}
		q += ` AND status NOT IN (` + strings.Join(marks, ",") + `)`
	}
	if leaseFenced(d) {
		q += ` AND next_attempt_at = ` + s.placeholder(len(args)+1)
		args = append(args, d.claimedUntil)
	}
	var applied bool
	err := sqlbusy.Retry(ctx, func(ctx context.Context) error {
		res, err := s.db.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		applied = n == 1
		return err
	})
	return applied, err
}

func (s *SQLStore) ListDeliveries(ctx context.Context, subscriberID string, limit int) ([]Delivery, error) {
	q := fmt.Sprintf("SELECT %s FROM %s", deliveryColumns, s.delTable)
	var args []any
	if subscriberID != "" {
		q += " WHERE subscriber_id = " + s.placeholder(1)
		args = append(args, subscriberID)
	}
	q += " ORDER BY created_at DESC"
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliveries(rows)
}

// LastDeliveryForEvent returns the most recently created delivery for
// subscriberID with the exact event name, or (nil, nil) if none exists.
func (s *SQLStore) LastDeliveryForEvent(ctx context.Context, subscriberID, event string) (*Delivery, error) {
	q := fmt.Sprintf("SELECT %s FROM %s WHERE subscriber_id = %s AND event = %s ORDER BY created_at DESC LIMIT 1",
		deliveryColumns, s.delTable, s.placeholder(1), s.placeholder(2))
	rows, err := s.db.QueryContext(ctx, q, subscriberID, event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ds, err := scanDeliveries(rows)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	return &ds[0], nil
}

// ListDeadDeliveries implements ReplayableStore.
func (s *SQLStore) ListDeadDeliveries(ctx context.Context, limit int) ([]Delivery, error) {
	q := fmt.Sprintf("SELECT %s FROM %s WHERE status = %s ORDER BY created_at DESC",
		deliveryColumns, s.delTable, s.placeholder(1))
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.QueryContext(ctx, q, string(StatusDead))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliveries(rows)
}

// ResetDelivery implements ReplayableStore; only a dead row changes.
func (s *SQLStore) ResetDelivery(ctx context.Context, id string) error {
	now := time.Now().UTC()
	q := fmt.Sprintf(`UPDATE %s SET status = %s, attempts = 0, last_error = '',
		next_attempt_at = %s, updated_at = %s WHERE id = %s AND status = %s`,
		s.delTable, s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4), s.placeholder(5))
	_, err := s.db.ExecContext(ctx, q, string(StatusPending), now, now, id, string(StatusDead))
	return err
}

func (s *SQLStore) DueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	q := fmt.Sprintf(`SELECT %s FROM %s AS d
		WHERE status = %s AND (next_attempt_at IS NULL OR next_attempt_at <= %s)
		ORDER BY %s`,
		deliveryColumns, s.delTable, s.placeholder(1), s.placeholder(2), s.dueOrder())
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.QueryContext(ctx, q, string(StatusPending), now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliveries(rows)
}

// ClaimDueDeliveries implements LeasedStore. A zero leasePeriod keeps the 30s
// default; a negative one is an error.
func (s *SQLStore) ClaimDueDeliveries(ctx context.Context, now time.Time, limit int, leasePeriod time.Duration) ([]Delivery, error) {
	if leasePeriod < 0 {
		return nil, fmt.Errorf("webhook: SQLStore.ClaimDueDeliveries: leasePeriod must be >= 0 (got %v)", leasePeriod)
	}
	if leasePeriod == 0 {
		leasePeriod = 30 * time.Second
	}
	if limit <= 0 {
		limit = 32
	}
	// text, so every bind is UTC (see normalizeSQLiteTimes); the lease written here
	now = now.UTC()
	if s.dialect == "postgres" {
		return s.claimPostgres(ctx, now, limit, leasePeriod)
	}
	return s.claimSqlite(ctx, now, limit, leasePeriod)
}

// ReapTerminalBefore deletes successful deliveries older than cutoff; dead
// ones are kept for Replay.
func (s *SQLStore) ReapTerminalBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	return reapTerminalSQL(ctx, s.db, fmt.Sprintf(
		`DELETE FROM %s WHERE status = %s AND updated_at < %s`,
		s.delTable, s.placeholder(1), s.placeholder(2)),
		string(StatusSuccess), cutoff)
}

func (s *SQLStore) releaseClaim(ctx context.Context, d Delivery, now time.Time) error {
	return sqlbusy.Retry(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET
			next_attempt_at = %s, updated_at = %s, attempts = attempts - 1
			WHERE id = %s AND next_attempt_at = %s`,
			s.delTable, s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4)),
			now.UTC(), now.UTC(), d.ID, d.claimedUntil)
		return err
	})
}

func reapTerminalSQL(ctx context.Context, db *sql.DB, stmt, status string, cutoff time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, stmt, status, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *SQLStore) claimPostgres(ctx context.Context, now time.Time, limit int, leasePeriod time.Duration) ([]Delivery, error) {
	order := s.dueOrder()
	q := fmt.Sprintf(`WITH due AS (
		SELECT id, next_attempt_at FROM %s AS d
		WHERE status = $2 AND (next_attempt_at IS NULL OR next_attempt_at <= $3)
		ORDER BY %s
		LIMIT %d
		FOR UPDATE SKIP LOCKED
	), claimed AS (
		UPDATE %s SET next_attempt_at = $1, updated_at = $1, attempts = attempts + 1
		WHERE id IN (SELECT id FROM due)
		RETURNING %s
	)
	SELECT claimed.* FROM claimed JOIN due AS d USING (id) ORDER BY %s`,
		s.delTable, order, limit, s.delTable, deliveryColumns, order)
	rows, err := s.db.QueryContext(ctx, q, now.Add(leasePeriod), string(StatusPending), now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claimed, err := scanDeliveries(rows)
	for i := range claimed {
		claimed[i].claimedUntil = claimed[i].NextAttemptAt
	}
	return claimed, err
}

func withSQLiteImmediate(ctx context.Context, db *sql.DB, op string, fn func(*sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			//gofastr:allow(poisonedconn) SQLite BEGIN IMMEDIATE claim: since SQLite 3.7.11 ROLLBACK aborts pending reads instead of failing, so its error here means no transaction is left active, and retiring the conn would only drop a :memory: database
			if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
				slog.Default().Warn("webhook: rolling back an abandoned "+op, "err", err)
			}
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	committed = err == nil
	return err
}

func (s *SQLStore) claimSqlite(ctx context.Context, now time.Time, limit int, leasePeriod time.Duration) ([]Delivery, error) {
	var claimed []Delivery
	err := withSQLiteImmediate(ctx, s.db, "claim", func(conn *sql.Conn) error {
		selQ := fmt.Sprintf(`SELECT %s FROM %s AS d
		WHERE status = ? AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
		ORDER BY %s LIMIT %d`, deliveryColumns, s.delTable, s.dueOrder(), limit)
		rows, err := conn.QueryContext(ctx, selQ, string(StatusPending), now)
		if err != nil {
			return err
		}
		claimed, err = scanDeliveries(rows)
		rows.Close()
		if err != nil || len(claimed) == 0 {
			return err
		}
		placeholders := make([]string, len(claimed))
		args := []any{now.Add(leasePeriod)}
		for i, d := range claimed {
			placeholders[i] = "?"
			args = append(args, d.ID)
		}
		updQ := fmt.Sprintf("UPDATE %s SET next_attempt_at = ?, updated_at = ?, attempts = attempts + 1 WHERE id IN (%s)",
			s.delTable, strings.Join(placeholders, ","))
		args = append([]any{args[0], now.Add(leasePeriod)}, args[1:]...)
		if _, err := conn.ExecContext(ctx, updQ, args...); err != nil {
			return err
		}
		for i := range claimed {
			claimed[i].Attempts++
			claimed[i].NextAttemptAt = now.Add(leasePeriod)
			claimed[i].UpdatedAt = now.Add(leasePeriod)
			claimed[i].claimedUntil = now.Add(leasePeriod)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSubscriber(r rowScanner, scoped bool) (*Subscriber, string, error) {
	var sub Subscriber
	var sealedAuth string
	var events string
	var active int
	var previousUntil sql.NullTime
	dest := []any{&sub.ID, &sub.URL, &sub.Secret, &events, &active, &sub.Created, &sealedAuth, &sub.PreviousSecret, &previousUntil, &sub.ConsecutiveFailures, &sub.Revision, &sub.CreatedBy}
	if scoped {
		dest = append(dest, &sub.Owner, &sub.Tenant)
	}
	err := r.Scan(dest...)
	if previousUntil.Valid {
		sub.PreviousSecretUntil = previousUntil.Time
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, "", nil
	case err != nil:
		return nil, "", err
	}
	sub.Active = active != 0
	sub.Paused = !sub.Active
	if events != "" {
		if err := json.Unmarshal([]byte(events), &sub.Events); err != nil {
			return nil, "", fmt.Errorf("webhook: subscriber %s: corrupt events column: %w", sub.ID, err)
		}
	}
	return &sub, sealedAuth, nil
}

func scanDeliveries(rows *sql.Rows) ([]Delivery, error) {
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var status, lastErr string
		var nextAt sql.NullTime
		if err := rows.Scan(&d.ID, &d.SubscriberID, &d.Event, &d.Payload, &d.Attempts,
			&status, &lastErr, &nextAt, &d.CreatedAt, &d.UpdatedAt, &d.Owner,
			&d.ResponseStatus, &d.ResponseBody); err != nil {
			return nil, err
		}
		d.Status = DeliveryStatus(status)
		d.LastError = lastErr
		if nextAt.Valid {
			d.NextAttemptAt = nextAt.Time
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

const deliveryColumns = "id, subscriber_id, event, payload, attempts, status, last_error, next_attempt_at, created_at, updated_at, owner, response_status, response_body"

func (s *SQLStore) dueOrder() string {
	idCollation := "BINARY"
	if s.dialect == "postgres" {
		idCollation = `"C"`
	}
	return "d.next_attempt_at ASC NULLS FIRST, d.id COLLATE " + idCollation
}

func placeholderList(count int, placeholder func(int) string) string {
	markers := make([]string, count)
	for i := range markers {
		markers[i] = placeholder(i + 1)
	}
	return strings.Join(markers, ", ")
}

// subUpsert never moves a stored subscriber to another scope: on a scoped
// table the update lands only where the stored owner and tenant match.
func (s *SQLStore) subUpsert() string {
	cols, guard := 12, ""
	if s.scoped {
		cols, guard = 14, `
		WHERE t.owner = EXCLUDED.owner AND t.tenant = EXCLUDED.tenant`
	}
	return fmt.Sprintf(`INSERT INTO %s AS t (%s)
		VALUES (%s)
		ON CONFLICT (id) DO UPDATE SET
			url     = EXCLUDED.url,
			secret  = EXCLUDED.secret,
			events  = EXCLUDED.events,
			active  = EXCLUDED.active,
			auth    = EXCLUDED.auth,
			previous_secret = EXCLUDED.previous_secret,
			previous_until  = EXCLUDED.previous_until,
			consecutive_failures = EXCLUDED.consecutive_failures,
			revision        = t.revision + 1%s
		RETURNING created, created_by, revision`, s.subTable, s.subColumns(), placeholderList(cols, s.placeholder), guard)
}

func (s *SQLStore) deliveryInsert() string {
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		s.delTable, deliveryColumns, placeholderList(13, s.placeholder))
}

func (s *SQLStore) deliveryUpdate(unclaimed bool) string {
	bump := ""
	if unclaimed {
		bump = ", attempts = attempts + 1"
	}
	return fmt.Sprintf(`UPDATE %s SET
		status = %s, last_error = %s, next_attempt_at = %s, updated_at = %s,
		response_status = %s, response_body = %s%s
		WHERE id = %s`, s.delTable,
		s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4),
		s.placeholder(5), s.placeholder(6), bump, s.placeholder(7))
}

func (s *SQLStore) placeholder(n int) string {
	if s.dialect == "postgres" {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

// RecordOutcome implements FailureCounter: a success zeroes the run, and a
// dead delivery extends an active subscriber's run and pauses it at pauseAt
// in one statement, so no other outcome lands between the two and only the
// call whose write turned the subscriber inactive is told it paused it.
func (s *SQLStore) RecordOutcome(ctx context.Context, id string, dead bool, pauseAt int) (bool, error) {
	if !dead {
		return false, sqlbusy.Retry(ctx, func(ctx context.Context) error {
			_, err := s.db.ExecContext(ctx, fmt.Sprintf(
				"UPDATE %s SET consecutive_failures = 0, revision = revision + 1 WHERE id = %s AND active = 1 AND consecutive_failures <> 0",
				s.subTable, s.placeholder(1)), id)
			return err
		})
	}
	q := fmt.Sprintf(`UPDATE %s SET consecutive_failures = consecutive_failures + 1, revision = revision + 1,
		active = CASE WHEN %s > 0 AND consecutive_failures + 1 >= %s THEN 0 ELSE active END
		WHERE id = %s AND active = 1
		RETURNING active`, s.subTable, s.placeholder(1), s.placeholder(2), s.placeholder(3))
	var paused bool
	err := sqlbusy.Retry(ctx, func(ctx context.Context) error {
		var active int
		err := s.db.QueryRowContext(ctx, q, pauseAt, pauseAt, id).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) {
			paused = false
			return nil
		}
		paused = err == nil && active == 0
		return err
	})
	return paused, err
}
