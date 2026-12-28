package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// ProcessModuleStore persists process modules' desired state and replica
// heartbeats. A revoke or upgrade is a desired_generation bump.
type ProcessModuleStore interface {
	// EnsureSchema creates the tables if absent; safe on every boot.
	EnsureSchema(ctx context.Context) error
	// Install writes a new row, or returns [ErrModuleInstalled].
	Install(ctx context.Context, d DesiredState) error
	// InstallOrUpdate inserts the row when absent and otherwise reconciles it with d, as [InstallOutcome] describes.
	InstallOrUpdate(ctx context.Context, d DesiredState) (InstallResult, error)
	// GetDesired returns the row, [ErrNoDesiredRow], or the SQL error.
	GetDesired(ctx context.Context, module string) (DesiredState, error)
	// ListDesired returns every row, ordered by module name.
	ListDesired(ctx context.Context) ([]DesiredState, error)
	// SetEnabled toggles enabled without bumping generation.
	SetEnabled(ctx context.Context, module string, enabled bool) error
	// BumpGeneration increments desired_generation and returns it.
	BumpGeneration(ctx context.Context, module string) (uint64, error)
	// SetEffectiveGrants replaces the grant set and bumps generation.
	SetEffectiveGrants(ctx context.Context, module string, grants []access.Permission) (uint64, error)
	// RemoveEffectiveGrants removes grants from the set and bumps generation. It refuses an empty grants.
	RemoveEffectiveGrants(ctx context.Context, module string, grants []access.Permission) (uint64, error)
	// SetMigrationsAppliedAt records when migrations finished; nil clears.
	SetMigrationsAppliedAt(ctx context.Context, module string, at *time.Time) error
	// RecordHeartbeat upserts a replica heartbeat row stamped now.
	RecordHeartbeat(ctx context.Context, module, replicaID string, observedGen uint64, phase string) error
	// LiveReplicas returns heartbeat rows newer than ttl.
	LiveReplicas(ctx context.Context, module string, ttl time.Duration) ([]ReplicaHeartbeat, error)
	// DeleteHeartbeat removes a replica's heartbeat row.
	DeleteHeartbeat(ctx context.Context, module, replicaID string) error
}

// DesiredState is one module's host-authored desired-state row.
type DesiredState struct {
	Module              string
	DesiredGeneration   uint64 // bumped on a grant change, revoke or upgrade
	Enabled             bool
	ArtifactSHA256      string              // approved executable digest
	EffectiveGrants     []access.Permission // approved grants, non-grantables removed
	RevokedGrants       []access.Permission // runtime-revoked grants; InstallOrUpdate does not restore them
	MigrationsAppliedAt *time.Time          // nil until the migration coordinator ran
}

// ReplicaHeartbeat is one replica's liveness row for a module.
type ReplicaHeartbeat struct {
	Module      string
	ReplicaID   string
	Generation  uint64
	Phase       string
	UpdatedAtMs int64
}

var (
	// ErrModuleInstalled is returned by [ProcessModuleStore.Install] when a row already exists.
	ErrModuleInstalled = errors.New("processmodule: module already installed")
	// ErrNoDesiredRow is returned by [ProcessModuleStore.GetDesired] when no row exists.
	ErrNoDesiredRow = errors.New("processmodule: no desired-state row")
)

// SQLProcessModuleStore is the SQL-backed [ProcessModuleStore], on SQLite or Postgres.
type SQLProcessModuleStore struct {
	db              *sql.DB
	dialect         migrate.Dialect
	afterGrantsRead func()
}

// NewSQLProcessModuleStore constructs a store over db. It does not call
// EnsureSchema, and errors when the dialect cannot be detected.
func NewSQLProcessModuleStore(db *sql.DB) (*SQLProcessModuleStore, error) {
	if db == nil {
		return nil, errors.New("processmodule: NewSQLProcessModuleStore(nil db)")
	}
	dialect, err := migrate.DetectDialectStrict(db)
	if err != nil {
		return nil, fmt.Errorf("processmodule: NewSQLProcessModuleStore: %w", err)
	}
	return &SQLProcessModuleStore{db: db, dialect: dialect}, nil
}

// Dialect reports the detected dialect (debug / introspection).
func (s *SQLProcessModuleStore) Dialect() migrate.Dialect { return s.dialect }

const (
	desiredTable   = "gofastr_process_modules"
	heartbeatTable = "gofastr_process_module_heartbeats"
	desiredColumns = "module, desired_generation, enabled, artifact_sha256, effective_grants, migrations_applied_at, revoked_grants"
)

// EnsureSchema creates the desired-state and heartbeat tables idempotently.
func (s *SQLProcessModuleStore) EnsureSchema(ctx context.Context) error {
	label, intType, boolType, boolDefault, grantsType := "sqlite", "INTEGER", "INTEGER", "0", "TEXT NOT NULL DEFAULT '[]'"
	if s.dialect == migrate.DialectPostgres {
		label, intType, boolType, boolDefault, grantsType = "postgres", "BIGINT", "BOOLEAN", "FALSE", "JSONB NOT NULL DEFAULT '[]'::jsonb"
	}
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			module TEXT PRIMARY KEY NOT NULL, desired_generation %s NOT NULL DEFAULT 1,
			enabled %s NOT NULL DEFAULT %s, artifact_sha256 TEXT NOT NULL,
			effective_grants %s, migrations_applied_at %s NULL, revoked_grants %s
		)`, query.QuoteFolded(desiredTable), intType, boolType, boolDefault, grantsType, intType, grantsType),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			module TEXT NOT NULL, replica_id TEXT NOT NULL,
			observed_generation %s NOT NULL DEFAULT 0, phase TEXT NOT NULL DEFAULT '',
			updated_at_ms %s NOT NULL, PRIMARY KEY (module, replica_id)
		)`, query.QuoteFolded(heartbeatTable), intType, intType),
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("processmodule: ensure schema (%s): %w", label, err)
		}
	}
	if err := s.addRevokedColumn(ctx, grantsType); err != nil {
		return err
	}
	registerProcessModuleExport()
	return nil
}

func registerProcessModuleExport() {
	datexport.Register(datexport.DataExporter{
		Name: desiredTable, Source: "processmodules", Table: desiredTable, PrimaryKey: "module",
		Columns: []string{"module", "desired_generation", "enabled", "artifact_sha256",
			"effective_grants", "migrations_applied_at", "revoked_grants"},
	})
}

func (s *SQLProcessModuleStore) addRevokedColumn(ctx context.Context, grantsType string) error {
	const col = "revoked_grants"
	clause := "ADD COLUMN"
	if s.dialect == migrate.DialectPostgres {
		clause = "ADD COLUMN IF NOT EXISTS"
	} else {
		live, err := migrate.ReadLiveColumns(ctx, s.db, desiredTable, s.dialect)
		if err != nil {
			return fmt.Errorf("processmodule: ensure schema: read columns: %w", err)
		}
		if _, ok := live[col]; ok {
			return nil
		}
	}
	alter := fmt.Sprintf("ALTER TABLE %s %s %s %s", query.QuoteFolded(desiredTable), clause, col, grantsType)
	if _, err := s.db.ExecContext(ctx, alter); err != nil {
		now, rerr := migrate.ReadLiveColumns(ctx, s.db, desiredTable, s.dialect)
		if _, ok := now[col]; rerr != nil || !ok {
			return fmt.Errorf("processmodule: ensure schema: add %s: %w", col, err)
		}
	}
	return nil
}

// Install writes a new desired-state row. Returns ErrModuleInstalled if a
// row already exists for the module.
func (s *SQLProcessModuleStore) Install(ctx context.Context, d DesiredState) error {
	if d.Module == "" {
		return errors.New("processmodule: Install: empty module name")
	}
	if d.DesiredGeneration == 0 {
		d.DesiredGeneration = 1
	}
	grantsJSON, err := marshalGrants(d.EffectiveGrants)
	if err != nil {
		return fmt.Errorf("processmodule: Install %q: %w", d.Module, err)
	}
	inserted, err := s.insertIfAbsent(ctx, s.db, d, grantsJSON)
	if err != nil {
		return fmt.Errorf("processmodule: Install %q: %w", d.Module, err)
	}
	if !inserted {
		return fmt.Errorf("processmodule: %w: %q", ErrModuleInstalled, d.Module)
	}
	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *SQLProcessModuleStore) insertIfAbsent(ctx context.Context, ex execer, d DesiredState, grantsJSON []byte) (bool, error) {
	revokedJSON, err := marshalGrants(d.RevokedGrants)
	if err != nil {
		return false, err
	}
	q := fmt.Sprintf(`INSERT INTO %s (`+desiredColumns+`) VALUES (%s) ON CONFLICT (module) DO NOTHING`,
		query.QuoteFolded(desiredTable), places(s.dialect, 7))
	res, err := ex.ExecContext(ctx, q, d.Module, int64(d.DesiredGeneration), boolToInt(d.Enabled),
		d.ArtifactSHA256, string(grantsJSON), timeToMillis(d.MigrationsAppliedAt), string(revokedJSON))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// InstallOutcome says what [ProcessModuleStore.InstallOrUpdate] did.
type InstallOutcome int

const (
	InstallCreated         InstallOutcome = iota + 1 // no row existed; inserted
	InstallUnchanged                                 // digest and grants match
	InstallArtifactChanged                           // digest differs; gen bumped, migrations cleared
	InstallGrantsChanged                             // grants add a grant; gen bumped, disabled
	InstallGrantsNarrowed                            // grants only drop grants; gen bumped, enabled stands
)

var installOutcomeNames = [...]string{
	InstallCreated: "created", InstallUnchanged: "unchanged",
	InstallArtifactChanged: "artifact-changed", InstallGrantsChanged: "grants-changed",
	InstallGrantsNarrowed: "grants-narrowed",
}

// String names the outcome for logs.
func (o InstallOutcome) String() string {
	if o > 0 && int(o) < len(installOutcomeNames) {
		return installOutcomeNames[o]
	}
	return "unknown"
}

// InstallResult is what [ProcessModuleStore.InstallOrUpdate] returns.
type InstallResult struct {
	Outcome        InstallOutcome
	Row            DesiredState        // row as stored after the call
	PreviousGrants []access.Permission // prior grant set on a grants change, else nil
}

func (s *SQLProcessModuleStore) selectDesiredSQL() string {
	return fmt.Sprintf(`SELECT `+desiredColumns+` FROM %s WHERE module = %s`, query.QuoteFolded(desiredTable), place(s.dialect, 1))
}

func (s *SQLProcessModuleStore) selectDesiredForUpdateSQL() string {
	return s.selectDesiredSQL() + boolLabel(s.dialect == migrate.DialectPostgres, " FOR UPDATE", "")
}

func (s *SQLProcessModuleStore) withTx(ctx context.Context, label, module string, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("processmodule: %s %q: begin: %w", label, module, err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("processmodule: %s %q: commit: %w", label, module, err)
	}
	return nil
}

func (s *SQLProcessModuleStore) readDesiredGen(ctx context.Context, tx *sql.Tx, label, module string) (uint64, error) {
	var gen int64
	sel := fmt.Sprintf(`SELECT desired_generation FROM %s WHERE module = %s`, query.QuoteFolded(desiredTable), place(s.dialect, 1))
	if err := tx.QueryRowContext(ctx, sel, module).Scan(&gen); err != nil {
		return 0, fmt.Errorf("processmodule: %s %q: readback: %w", label, module, err)
	}
	return uint64(gen), nil
}

func (s *SQLProcessModuleStore) execBumpTx(ctx context.Context, tx *sql.Tx, label, module, upd string, args ...any) (uint64, error) {
	res, err := tx.ExecContext(ctx, upd, args...)
	if err != nil {
		return 0, fmt.Errorf("processmodule: %s %q: update: %w", label, module, err)
	}
	if err := AssertRow(res, module); err != nil {
		return 0, err
	}
	return s.readDesiredGen(ctx, tx, label, module)
}

// InstallOrUpdate is the boot-time install; see [ProcessModuleStore].
func (s *SQLProcessModuleStore) InstallOrUpdate(ctx context.Context, d DesiredState) (InstallResult, error) {
	if d.Module == "" {
		return InstallResult{}, errors.New("processmodule: InstallOrUpdate: empty module name")
	}
	if d.DesiredGeneration == 0 {
		d.DesiredGeneration = 1
	}
	grantsJSON, err := marshalGrants(d.EffectiveGrants)
	if err != nil {
		return InstallResult{}, fmt.Errorf("processmodule: InstallOrUpdate %q: %w", d.Module, err)
	}
	var res InstallResult
	err = s.withTx(ctx, "InstallOrUpdate", d.Module, func(tx *sql.Tx) error {
		inserted, err := s.insertIfAbsent(ctx, tx, d, grantsJSON)
		if err != nil {
			return fmt.Errorf("processmodule: InstallOrUpdate %q: insert: %w", d.Module, err)
		}
		if inserted {
			res = InstallResult{Outcome: InstallCreated, Row: d}
			return nil
		}
		res, err = s.reconcileDesiredTx(ctx, tx, d)
		return err
	})
	return res, err
}

func (s *SQLProcessModuleStore) reconcileDesiredTx(ctx context.Context, tx *sql.Tx, d DesiredState) (InstallResult, error) {
	sel := s.selectDesiredForUpdateSQL()
	prev, err := scanDesired(tx.QueryRowContext(ctx, sel, d.Module))
	if err != nil {
		return InstallResult{}, fmt.Errorf("processmodule: InstallOrUpdate %q: read: %w", d.Module, err)
	}
	res, upd, args, err := s.planDesiredUpdate(prev, d)
	if err != nil {
		return InstallResult{}, fmt.Errorf("processmodule: InstallOrUpdate %q: %w", d.Module, err)
	}
	if upd != "" {
		r, err := tx.ExecContext(ctx, upd, args...)
		if err != nil {
			return InstallResult{}, fmt.Errorf("processmodule: InstallOrUpdate %q: update: %w", d.Module, err)
		}
		if err := AssertRow(r, d.Module); err != nil {
			return InstallResult{}, err
		}
		prev, err = scanDesired(tx.QueryRowContext(ctx, sel, d.Module))
		if err != nil {
			return InstallResult{}, fmt.Errorf("processmodule: InstallOrUpdate %q: readback: %w", d.Module, err)
		}
	}
	res.Row = prev
	return res, nil
}

func (s *SQLProcessModuleStore) planDesiredUpdate(prev, d DesiredState) (InstallResult, string, []any, error) {
	target := mergedTargetGrants(prev, d.EffectiveGrants)
	grantsJSON, err := marshalGrants(target)
	if err != nil {
		return InstallResult{}, "", nil, err
	}
	artifactChanged := asciicase.Lower(prev.ArtifactSHA256) != asciicase.Lower(d.ArtifactSHA256)
	unstamp := boolLabel(artifactChanged, ", migrations_applied_at = NULL", "")
	qt, p := query.QuoteFolded(desiredTable), func(n int) string { return place(s.dialect, n) }
	switch {
	case !grantsWithin(target, prev.EffectiveGrants):
		upd := fmt.Sprintf(`UPDATE %s SET effective_grants = %s, artifact_sha256 = %s, enabled = %s, desired_generation = desired_generation + 1%s WHERE module = %s`,
			qt, p(1), p(2), p(3), unstamp, p(4))
		return InstallResult{Outcome: InstallGrantsChanged, PreviousGrants: prev.EffectiveGrants}, upd,
			[]any{string(grantsJSON), d.ArtifactSHA256, boolToInt(false), d.Module}, nil
	case !sameGrantSet(prev.EffectiveGrants, target):
		upd := fmt.Sprintf(`UPDATE %s SET effective_grants = %s, artifact_sha256 = %s, desired_generation = desired_generation + 1%s WHERE module = %s`,
			qt, p(1), p(2), unstamp, p(3))
		return InstallResult{Outcome: InstallGrantsNarrowed, PreviousGrants: prev.EffectiveGrants}, upd,
			[]any{string(grantsJSON), d.ArtifactSHA256, d.Module}, nil
	case artifactChanged:
		upd := fmt.Sprintf(`UPDATE %s SET artifact_sha256 = %s, desired_generation = desired_generation + 1%s WHERE module = %s`,
			qt, p(1), unstamp, p(2))
		return InstallResult{Outcome: InstallArtifactChanged}, upd, []any{d.ArtifactSHA256, d.Module}, nil
	default:
		return InstallResult{Outcome: InstallUnchanged}, "", nil, nil
	}
}

func mergedTargetGrants(prev DesiredState, requested []access.Permission) []access.Permission {
	target := withoutRevoked(requested, prev.RevokedGrants)
	for _, g := range prev.EffectiveGrants {
		if !slices.Contains(target, g) && access.ScopeMatch(requested, g) {
			target = append(target, g)
		}
	}
	return target
}

func withoutRevoked(grants, revoked []access.Permission) []access.Permission {
	if len(revoked) == 0 {
		return grants
	}
	return slices.DeleteFunc(slices.Clone(grants), func(g access.Permission) bool {
		return access.ScopeMatch(revoked, g)
	})
}

func grantsWithin(a, b []access.Permission) bool {
	for _, g := range a {
		if !slices.Contains(b, g) {
			return false
		}
	}
	return true
}

func unionGrants(a, b []access.Permission) []access.Permission {
	out := slices.Clone(a)
	for _, g := range b {
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

func sameGrantSet(a, b []access.Permission) bool {
	norm := func(g []access.Permission) []access.Permission {
		out := slices.Clone(g)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}

// GetDesired returns the desired-state row, or ErrNoDesiredRow if absent.
func (s *SQLProcessModuleStore) GetDesired(ctx context.Context, module string) (DesiredState, error) {
	d, err := scanDesired(s.db.QueryRowContext(ctx, s.selectDesiredSQL(), module))
	if errors.Is(err, sql.ErrNoRows) {
		return DesiredState{}, fmt.Errorf("processmodule: %w: %q", ErrNoDesiredRow, module)
	}
	return d, err
}

// ListDesired returns every desired-state row, ordered by module name.
func (s *SQLProcessModuleStore) ListDesired(ctx context.Context) ([]DesiredState, error) {
	q := fmt.Sprintf(`SELECT `+desiredColumns+` FROM %s ORDER BY module ASC`, query.QuoteFolded(desiredTable))
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("processmodule: ListDesired: %w", err)
	}
	defer rows.Close()
	var out []DesiredState
	for rows.Next() {
		d, err := scanDesired(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SetEnabled toggles enabled without bumping generation.
func (s *SQLProcessModuleStore) SetEnabled(ctx context.Context, module string, enabled bool) error {
	return s.updateDesired(ctx, "SetEnabled", module, "enabled", boolToInt(enabled))
}

func (s *SQLProcessModuleStore) updateDesired(ctx context.Context, label, module, setCol string, val any) error {
	q := fmt.Sprintf(`UPDATE %s SET %s = %s WHERE module = %s`,
		query.QuoteFolded(desiredTable), setCol, place(s.dialect, 1), place(s.dialect, 2))
	res, err := s.db.ExecContext(ctx, q, val, module)
	if err != nil {
		return fmt.Errorf("processmodule: %s %q: %w", label, module, err)
	}
	return AssertRow(res, module)
}

// BumpGeneration atomically increments desired_generation and returns the new value.
func (s *SQLProcessModuleStore) BumpGeneration(ctx context.Context, module string) (uint64, error) {
	var gen uint64
	err := s.withTx(ctx, "BumpGeneration", module, func(tx *sql.Tx) error {
		upd := fmt.Sprintf(`UPDATE %s SET desired_generation = desired_generation + 1 WHERE module = %s`,
			query.QuoteFolded(desiredTable), place(s.dialect, 1))
		var err error
		gen, err = s.execBumpTx(ctx, tx, "BumpGeneration", module, upd, module)
		return err
	})
	return gen, err
}

// SetEffectiveGrants replaces the effective grant JSON AND bumps generation.
func (s *SQLProcessModuleStore) SetEffectiveGrants(ctx context.Context, module string, grants []access.Permission) (uint64, error) {
	grantsJSON, err := marshalGrants(grants)
	if err != nil {
		return 0, fmt.Errorf("processmodule: SetEffectiveGrants %q: %w", module, err)
	}
	var gen uint64
	err = s.withTx(ctx, "SetEffectiveGrants", module, func(tx *sql.Tx) error {
		prev, err := scanDesired(tx.QueryRowContext(ctx, s.selectDesiredForUpdateSQL(), module))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("processmodule: %w: %q", ErrNoDesiredRow, module)
		}
		if err != nil {
			return fmt.Errorf("processmodule: SetEffectiveGrants %q: read: %w", module, err)
		}
		inGrants := func(g access.Permission) bool { return slices.Contains(grants, g) }
		dropped := slices.DeleteFunc(slices.Clone(prev.EffectiveGrants), inGrants)
		revoked := slices.DeleteFunc(unionGrants(prev.RevokedGrants, dropped), inGrants)
		revokedJSON, err := marshalGrants(revoked)
		if err != nil {
			return fmt.Errorf("processmodule: SetEffectiveGrants %q: %w", module, err)
		}
		upd := fmt.Sprintf(`UPDATE %s SET effective_grants = %s, revoked_grants = %s, desired_generation = desired_generation + 1 WHERE module = %s`,
			query.QuoteFolded(desiredTable), place(s.dialect, 1), place(s.dialect, 2), place(s.dialect, 3))
		gen, err = s.execBumpTx(ctx, tx, "SetEffectiveGrants", module, upd, string(grantsJSON), string(revokedJSON), module)
		return err
	})
	return gen, err
}

var errNoGrantsNamed = errors.New("names no grant")

const removeGrantsAttempts = 8

// RemoveEffectiveGrants removes grants from the effective set and bumps
// generation, retrying while other writes move the generation.
func (s *SQLProcessModuleStore) RemoveEffectiveGrants(ctx context.Context, module string, grants []access.Permission) (uint64, error) {
	if len(grants) == 0 {
		return 0, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: %w", module, errNoGrantsNamed)
	}
	upd := fmt.Sprintf(`UPDATE %s SET effective_grants = %s, revoked_grants = %s, desired_generation = desired_generation + 1 WHERE module = %s AND desired_generation = %s`,
		query.QuoteFolded(desiredTable), place(s.dialect, 1), place(s.dialect, 2), place(s.dialect, 3), place(s.dialect, 4))
	for range removeGrantsAttempts {
		gen, updated, err := s.tryRemoveEffectiveGrants(ctx, upd, module, grants)
		if err != nil || updated {
			return gen, err
		}
	}
	return 0, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: generation kept moving after %d attempts", module, removeGrantsAttempts)
}

func (s *SQLProcessModuleStore) tryRemoveEffectiveGrants(ctx context.Context, upd, module string, grants []access.Permission) (uint64, bool, error) {
	d, err := s.GetDesired(ctx, module)
	if err != nil {
		return 0, false, err
	}
	if d.DesiredGeneration > math.MaxInt64-1 {
		return 0, false, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: generation %d out of range", module, d.DesiredGeneration)
	}
	kept := withoutRevoked(d.EffectiveGrants, grants)
	if err := validateRevokedGrants(module, d.EffectiveGrants, kept, grants); err != nil {
		return 0, false, err
	}
	grantsJSON, err := marshalGrants(kept)
	if err != nil {
		return 0, false, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: %w", module, err)
	}
	revokedJSON, err := marshalGrants(unionGrants(d.RevokedGrants, grants))
	if err != nil {
		return 0, false, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: %w", module, err)
	}
	if s.afterGrantsRead != nil {
		s.afterGrantsRead()
	}
	res, err := s.db.ExecContext(ctx, upd, string(grantsJSON), string(revokedJSON), module, int64(d.DesiredGeneration))
	if err != nil {
		return 0, false, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: update: %w", module, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("processmodule: RemoveEffectiveGrants %q: rows: %w", module, err)
	}
	return d.DesiredGeneration + 1, n == 1, nil
}

func validateRevokedGrants(module string, held, kept, grants []access.Permission) error {
	for _, revoked := range grants {
		if !access.ValidScope(string(revoked)) || !slices.ContainsFunc(held, func(h access.Permission) bool {
			return access.ScopeMatch([]access.Permission{revoked}, h)
		}) {
			return fmt.Errorf("processmodule: RemoveEffectiveGrants %q: revoke %q covers no held grant; revoke a held wildcard in full or replace the effective set", module, revoked)
		}
		for _, h := range kept {
			if grantsOverlap(revoked, h) {
				return fmt.Errorf("processmodule: RemoveEffectiveGrants %q: revoke %q partially overlaps held grant %q; revoke the wildcard in full or replace the effective set", module, revoked, h)
			}
		}
	}
	return nil
}

func grantsOverlap(a, b access.Permission) bool {
	resA, verbA, _ := strings.Cut(string(a), ":")
	resB, verbB, _ := strings.Cut(string(b), ":")
	return (resA == resB || resA == "*" || resB == "*") && (verbA == verbB || verbA == "*" || verbB == "*")
}

// SetMigrationsAppliedAt records (or clears) the migrations-applied timestamp.
func (s *SQLProcessModuleStore) SetMigrationsAppliedAt(ctx context.Context, module string, at *time.Time) error {
	return s.updateDesired(ctx, "SetMigrationsAppliedAt", module, "migrations_applied_at", timeToMillis(at))
}

func (s *SQLProcessModuleStore) setMigrationsAppliedFor(ctx context.Context, module, artifactSHA256 string, at time.Time) (bool, error) {
	q := fmt.Sprintf(`UPDATE %s SET migrations_applied_at = %s WHERE module = %s AND LOWER(artifact_sha256) = LOWER(%s)`,
		query.QuoteFolded(desiredTable), place(s.dialect, 1), place(s.dialect, 2), place(s.dialect, 3))
	res, err := s.db.ExecContext(ctx, q, timeToMillis(&at), module, artifactSHA256)
	if err != nil {
		return false, fmt.Errorf("processmodule: SetMigrationsAppliedAt %q: %w", module, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("processmodule: SetMigrationsAppliedAt %q: %w", module, err)
	}
	if n == 1 {
		return true, nil
	}
	_, err = s.GetDesired(ctx, module)
	return false, err
}

// RecordHeartbeat upserts a replica heartbeat row.
func (s *SQLProcessModuleStore) RecordHeartbeat(ctx context.Context, module, replicaID string, observedGen uint64, phase string) error {
	if module == "" || replicaID == "" {
		return errors.New("processmodule: RecordHeartbeat: empty module or replica_id")
	}
	q := fmt.Sprintf(`INSERT INTO %s (module, replica_id, observed_generation, phase, updated_at_ms) VALUES (%s)
		ON CONFLICT (module, replica_id) DO UPDATE SET
			observed_generation = EXCLUDED.observed_generation, phase = EXCLUDED.phase, updated_at_ms = EXCLUDED.updated_at_ms`,
		query.QuoteFolded(heartbeatTable), places(s.dialect, 5))
	if _, err := s.db.ExecContext(ctx, q, module, replicaID, int64(observedGen), phase, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("processmodule: RecordHeartbeat %q/%q: %w", module, replicaID, err)
	}
	return nil
}

// LiveReplicas returns heartbeat rows whose updated_at is within now-ttl..now.
func (s *SQLProcessModuleStore) LiveReplicas(ctx context.Context, module string, ttl time.Duration) ([]ReplicaHeartbeat, error) {
	q := fmt.Sprintf(`SELECT module, replica_id, observed_generation, phase, updated_at_ms FROM %s
		WHERE module = %s AND updated_at_ms >= %s ORDER BY replica_id ASC`,
		query.QuoteFolded(heartbeatTable), place(s.dialect, 1), place(s.dialect, 2))
	rows, err := s.db.QueryContext(ctx, q, module, time.Now().Add(-ttl).UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("processmodule: LiveReplicas %q: %w", module, err)
	}
	defer rows.Close()
	var out []ReplicaHeartbeat
	for rows.Next() {
		var h ReplicaHeartbeat
		var gen int64
		if err := rows.Scan(&h.Module, &h.ReplicaID, &gen, &h.Phase, &h.UpdatedAtMs); err != nil {
			return nil, err
		}
		h.Generation = uint64(gen)
		out = append(out, h)
	}
	return out, rows.Err()
}

// DeleteHeartbeat removes a replica's heartbeat row.
func (s *SQLProcessModuleStore) DeleteHeartbeat(ctx context.Context, module, replicaID string) error {
	q := fmt.Sprintf(`DELETE FROM %s WHERE module = %s AND replica_id = %s`,
		query.QuoteFolded(heartbeatTable), place(s.dialect, 1), place(s.dialect, 2))
	if _, err := s.db.ExecContext(ctx, q, module, replicaID); err != nil {
		return fmt.Errorf("processmodule: DeleteHeartbeat %q/%q: %w", module, replicaID, err)
	}
	return nil
}

// AssertRow returns [ErrNoDesiredRow] (wrapped) when res affected no row.
func AssertRow(res sql.Result, module string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("processmodule: %q: rows affected: %w", module, err)
	}
	if n == 0 {
		return fmt.Errorf("processmodule: %w: %q", ErrNoDesiredRow, module)
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDesired(sc scanner) (DesiredState, error) {
	var (
		d                     DesiredState
		gen                   int64
		grantsRaw, revokedRaw string
		migMs                 sql.NullInt64
		enabledVal            any
	)
	if err := sc.Scan(&d.Module, &gen, &enabledVal, &d.ArtifactSHA256, &grantsRaw, &migMs, &revokedRaw); err != nil {
		return DesiredState{}, err
	}
	d.DesiredGeneration, d.Enabled = uint64(gen), enabledBool(enabledVal)
	d.EffectiveGrants, d.RevokedGrants = unmarshalGrants(grantsRaw), unmarshalGrants(revokedRaw)
	if migMs.Valid {
		t := time.UnixMilli(migMs.Int64)
		d.MigrationsAppliedAt = &t
	}
	return d, nil
}

func enabledBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	case []byte:
		return len(x) > 0 && (x[0] == '1' || x[0] == 't' || x[0] == 'T')
	case string:
		return x == "t" || x == "true" || x == "1"
	}
	return false
}

func marshalGrants(grants []access.Permission) ([]byte, error) {
	b, err := json.Marshal(grantsAsStrings(grants))
	if err != nil {
		return nil, fmt.Errorf("marshal grants: %w", err)
	}
	return b, nil
}

func unmarshalGrants(raw string) []access.Permission {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil
	}
	var strs []string
	if json.Unmarshal([]byte(raw), &strs) != nil || len(strs) == 0 {
		return nil
	}
	out := make([]access.Permission, len(strs))
	for i, s := range strs {
		out[i] = access.Permission(s)
	}
	return out
}

func place(dialect migrate.Dialect, n int) string {
	if dialect == migrate.DialectPostgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

func places(dialect migrate.Dialect, n int) string {
	ps := make([]string, n)
	for i := range ps {
		ps[i] = place(dialect, i+1)
	}
	return strings.Join(ps, ", ")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func timeToMillis(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}
