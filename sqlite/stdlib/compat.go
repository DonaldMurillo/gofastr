package stdlib

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net/url"
	"strings"
)

// GoFastr and the apps built on it were written against mattn/go-sqlite3.
// modernc.org/sqlite differs from it in two defaults that are silent when they
// change and expensive when they bite, so every DSN opened through the
// "sqlite3" name gets them restored. A third default below is not a
// compatibility restoration at all — see foreignKeysParam. A caller who sets
// any of them explicitly wins.

// modernc's default bind format for time.Time is Go's String() output —
// "2026-07-20 23:59:59.123456789 +0000 UTC". Nothing in GoFastr parses that:
// battery/auth's parseTimeFlex, framework/outbox's layout probe, and every
// hand-rolled timestamp scan expect either RFC3339 or the SQLite/mattn
// layout. A timestamp written in the default format therefore reads back as
// the zero time, which made every session look expired.
//
// "_time_format=sqlite" yields YYYY-MM-DD HH:MM:SS.SSSSSSSSS[+-]HH:MM, which
// is byte-identical to what mattn/go-sqlite3 wrote. Databases created before
// the driver swap stay readable, and no data migration is required.
const timeFormatParam = "_time_format=sqlite"

// mattn defaulted busy_timeout to 5000ms; modernc defaults to 0, so a second
// writer gets SQLITE_BUSY immediately instead of waiting for the first to
// finish. SQLite allows one writer at a time, so any app serving concurrent
// requests relies on that wait.
const busyTimeoutParam = "_pragma=busy_timeout(5000)"

// busy_timeout only covers waiting for a lock. A DEFERRED transaction (SQLite's
// default BEGIN) that reads first holds a snapshot; when another connection
// commits before its first write, that write cannot upgrade and fails with
// SQLITE_BUSY_SNAPSHOT at once, with no wait. The CRUD delete reads the row
// for the audit snapshot before it deletes, so a background writer (a job
// queue) turned a plain DELETE into a 500. BEGIN IMMEDIATE takes the write
// lock up front, where busy_timeout does apply. modernc keeps read-only
// transactions (sql.TxOptions{ReadOnly: true}) deferred.
const txLockParam = "_txlock=immediate"

// SQLite ignores FOREIGN KEY constraints unless foreign_keys is enabled on
// the connection, and it is off by default — in modernc, in mattn, and in
// the SQLite C library itself. This is therefore NOT a mattn-parity fix like
// the two above: both drivers behave the same, and both behave badly for us.
//
// AutoMigrate emits FOREIGN KEY clauses for every declared relation
// (framework/migrate: foreignKeyClauses), so an app reads its schema as
// though referential integrity were enforced. With the pragma off none of it
// is: a create that sets author_id to an id naming no row inserts cleanly and
// the dangling reference is permanent. PostgreSQL enforces the same
// constraints without being asked, so the same application code was already
// getting two different guarantees depending on the database behind it.
//
// Turning it on is a behavior change for any app that has been writing
// dangling references: those writes now fail. That is the point — but it is
// why it ships as a documented breaking change and why "_pragma=foreign_keys(0)"
// in the DSN still wins for an app that needs the old behavior while it
// cleans up.
const foreignKeysParam = "_pragma=foreign_keys(1)"

// File-backed writable SQLite databases default to WAL, in-memory temp storage,
// and a 32 MiB page cache (on native builds), plus PRAGMA synchronous=NORMAL
// applied per connection only once PRAGMA journal_mode confirms WAL is active.
// Callers who set any of these pragmas or query parameters explicitly win.
const (
	journalModeParam = "_pragma=journal_mode(WAL)"
	tempStoreParam   = "_pragma=temp_store(MEMORY)"
	cacheSizeParam   = "_pragma=cache_size(-32000)"
)

// stripLeadingSQLComments removes leading whitespace and SQL comments (/*...*/
// and --...\n) so pragma detection matches what SQLite's parser sees.
func stripLeadingSQLComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "/*") {
			end := strings.Index(s[2:], "*/")
			if end < 0 {
				return s
			}
			s = s[2+end+2:]
			continue
		}
		if strings.HasPrefix(s, "--") {
			nl := strings.IndexByte(s, '\n')
			if nl < 0 {
				return ""
			}
			s = s[nl+1:]
			continue
		}
		return s
	}
}

// stripPragmaMainSchema removes an optional leading `main.` schema qualifier
// (in any of SQLite's identifier quoting forms) from a lowercased pragma value.
func stripPragmaMainSchema(value string) string {
	value = stripLeadingSQLComments(value)
	for _, schema := range []string{"main", `"main"`, "'main'", "`main`", "[main]"} {
		rest, ok := strings.CutPrefix(value, schema)
		if !ok {
			continue
		}
		rest = stripLeadingSQLComments(rest)
		if afterDot, hasDot := strings.CutPrefix(rest, "."); hasDot {
			return stripLeadingSQLComments(afterDot)
		}
	}
	return value
}

func trimPragmaName(value, name string) (string, bool) {
	for _, spelling := range []string{name, `"` + name + `"`, "'" + name + "'", "`" + name + "`", "[" + name + "]"} {
		if rest, ok := strings.CutPrefix(value, spelling); ok {
			rest = stripLeadingSQLComments(rest)
			if strings.HasPrefix(rest, "(") || strings.HasPrefix(rest, "=") {
				return rest, true
			}
		}
	}
	return "", false
}

// hasPragmaAssignment recognizes the assignment forms accepted by SQLite,
// including leading SQL comments and main-schema-qualified pragmas such as
// main.synchronous(FULL).
func hasPragmaAssignment(values url.Values, name string) bool {
	for _, raw := range values["_pragma"] {
		value := stripPragmaMainSchema(strings.ToLower(raw))
		if _, ok := trimPragmaName(value, name); ok {
			return true
		}
	}
	return false
}

func isTruthySwitch(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func isFileBackedWritableDSN(path string, values url.Values) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.EqualFold(trimmed, ":memory:") {
		return false
	}
	if bare, isURI := strings.CutPrefix(trimmed, "file:"); isURI {
		if strings.TrimLeft(bare, "/") == "" || strings.EqualFold(bare, ":memory:") {
			return false
		}
	}
	mode := strings.ToLower(strings.TrimSpace(values.Get("mode")))
	if mode == "memory" || mode == "ro" {
		return false
	}
	if isTruthySwitch(values.Get("immutable")) || isTruthySwitch(values.Get("_query_only")) || hasPragmaAssignment(values, "query_only") {
		return false
	}
	return true
}

func hasForeignKeysChoice(values url.Values) bool {
	return hasPragmaAssignment(values, "foreign_keys") ||
		values.Get("_foreign_keys") != "" || values.Get("_fk") != ""
}

func hasJournalModeChoice(values url.Values) bool {
	return hasPragmaAssignment(values, "journal_mode") ||
		values.Get("_journal_mode") != "" || values.Get("_journal") != ""
}

func hasSynchronousChoice(values url.Values) bool {
	return hasPragmaAssignment(values, "synchronous") ||
		values.Get("_synchronous") != "" || values.Get("_sync") != ""
}

func hasTempStoreChoice(values url.Values) bool {
	return hasPragmaAssignment(values, "temp_store") ||
		values.Get("_temp_store") != ""
}

func hasCacheSizeChoice(values url.Values) bool {
	return hasPragmaAssignment(values, "cache_size") ||
		values.Get("_cache_size") != ""
}

type filePragmaDefault struct {
	hasChoice func(url.Values) bool
	fallback  string
	param     string
	enabled   bool
}

var fileBackedPragmaDefaults = []filePragmaDefault{
	{hasJournalModeChoice, "journal", journalModeParam, true},
	{hasTempStoreChoice, "temp_store", tempStoreParam, true},
	{hasCacheSizeChoice, "cache_size", cacheSizeParam, includeCacheSizeDefault},
}

func appendFileBackedDefaults(values url.Values, queryErr error, lowerQuery string, add func(string)) bool {
	for _, d := range fileBackedPragmaDefaults {
		if d.enabled && !d.hasChoice(values) && (queryErr == nil || !strings.Contains(lowerQuery, d.fallback)) {
			add(d.param)
		}
	}
	return !hasSynchronousChoice(values) && (queryErr == nil || !strings.Contains(lowerQuery, "sync"))
}

// buildCompatDSNs returns the DSN with all applicable defaults (fullDSN), the
// DSN without file-backed write defaults for read-only fallback (baseDSN), and
// whether the connection should set PRAGMA synchronous=NORMAL once SQLite
// confirms WAL journal mode is active.
func buildCompatDSNs(dsn string) (fullDSN, baseDSN string, wantNormalSync bool) {
	path, query, _ := strings.Cut(dsn, "?")
	values, queryErr := url.ParseQuery(query)
	lowerQuery := ""
	if queryErr != nil {
		lowerQuery = strings.ToLower(query)
	}
	out := dsn
	add := func(param string) {
		sep := "?"
		if strings.IndexByte(out, '?') >= 0 {
			sep = "&"
		}
		out += sep + param
	}
	// Modernc uses the first value for these settings. Insert the default
	// ahead of an explicitly blank value so it can take effect.
	addFirstValue := func(key, param string) {
		if values.Has(key) {
			_, existing, _ := strings.Cut(out, "?")
			out = path + "?" + param + "&" + existing
			return
		}
		add(param)
	}
	if values.Get("_time_format") == "" && values.Get("_time_integer_format") == "" {
		addFirstValue("_time_format", timeFormatParam)
	}
	if values.Get("_busy_timeout") == "" && values.Get("_timeout") == "" && !hasPragmaAssignment(values, "busy_timeout") {
		add(busyTimeoutParam)
	}
	// Keep the conservative foreign-key fallback for malformed queries.
	if !hasForeignKeysChoice(values) && (queryErr == nil || !strings.Contains(lowerQuery, "foreign_keys")) {
		add(foreignKeysParam)
	}
	if values.Get("_txlock") == "" {
		addFirstValue("_txlock", txLockParam)
	}
	baseDSN = out
	if isFileBackedWritableDSN(path, values) {
		wantNormalSync = appendFileBackedDefaults(values, queryErr, lowerQuery, add)
	}
	return out, baseDSN, wantNormalSync
}

// withCompatDefaults adds the defaults above to a DSN, skipping any the
// caller already chose. _time_integer_format counts as choosing a time format:
// modernc ignores _time_format entirely when it is set.
func withCompatDefaults(dsn string) string {
	full, _, _ := buildCompatDSNs(dsn)
	return full
}

// isSQLiteReadOnlyErr reports whether err carries SQLite primary result code
// SQLITE_READONLY (8), including extended codes such as
// SQLITE_READONLY_DIRECTORY (1544).
func isSQLiteReadOnlyErr(err error) bool {
	type sqliteCoder interface {
		error
		Code() int
	}
	if se, ok := errors.AsType[sqliteCoder](err); ok {
		return se.Code()&0xff == 8
	}
	return false
}

func isWALMode(ctx context.Context, conn driver.Conn) (bool, error) {
	qc, ok := conn.(driver.QueryerContext)
	if !ok {
		return false, nil
	}
	rows, err := qc.QueryContext(ctx, "PRAGMA journal_mode", nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	vals := make([]driver.Value, 1)
	if err := rows.Next(vals); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	mode, _ := vals[0].(string)
	if b, ok := vals[0].([]byte); ok {
		mode = string(b)
	}
	return strings.EqualFold(mode, "wal"), nil
}

func finishConn(ctx context.Context, conn driver.Conn, wantNormalSync bool) (driver.Conn, error) {
	if !wantNormalSync {
		return conn, nil
	}
	wal, err := isWALMode(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if wal {
		if ec, ok := conn.(driver.ExecerContext); ok {
			if _, err := ec.ExecContext(ctx, "PRAGMA synchronous=NORMAL", nil); err != nil {
				_ = conn.Close()
				return nil, err
			}
		}
	}
	return conn, nil
}

// compatDriver wraps modernc's driver so the defaults reach every DSN,
// including DSNs written by host applications that know nothing about this
// package.
type compatDriver struct{ inner driver.Driver }

func (d compatDriver) Open(dsn string) (driver.Conn, error) {
	fullDSN, baseDSN, wantNormalSync := buildCompatDSNs(dsn)
	conn, err := d.inner.Open(fullDSN)
	if err != nil && fullDSN != baseDSN && isSQLiteReadOnlyErr(err) {
		return d.inner.Open(baseDSN)
	}
	if err != nil {
		return nil, err
	}
	return finishConn(context.Background(), conn, wantNormalSync)
}

// OpenConnector keeps database/sql on the DriverContext path (one DSN parse
// per sql.Open rather than per connection) when the inner driver supports it.
func (d compatDriver) OpenConnector(dsn string) (driver.Connector, error) {
	fullDSN, baseDSN, wantNormalSync := buildCompatDSNs(dsn)
	fallback := ""
	if fullDSN != baseDSN {
		fallback = baseDSN
	}
	var inner driver.Connector = dsnConnector{dsn: fullDSN, driver: d.inner}
	if dc, ok := d.inner.(driver.DriverContext); ok {
		c, err := dc.OpenConnector(fullDSN)
		if err != nil {
			return nil, err
		}
		inner = c
	}
	return compatConnector{
		Connector:      inner,
		driver:         d,
		fallbackDSN:    fallback,
		wantNormalSync: wantNormalSync,
	}, nil
}

// compatConnector answers Driver with the compat driver, not the one it
// wraps. sql.DB.Driver returns its connector's driver, and a caller that
// opens a second handle from it (core/tracing.OpenDB does, to wrap the
// connections) would otherwise get modernc's bare driver: no time
// format, no foreign keys, none of the defaults above. Timestamps then
// went to disk in Go's String format, which the next start could not
// read back.
type compatConnector struct {
	driver.Connector
	driver         compatDriver
	fallbackDSN    string
	wantNormalSync bool
}

func (c compatConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil && c.fallbackDSN != "" && isSQLiteReadOnlyErr(err) {
		return c.driver.inner.Open(c.fallbackDSN)
	}
	if err != nil {
		return nil, err
	}
	return finishConn(ctx, conn, c.wantNormalSync)
}

func (c compatConnector) Driver() driver.Driver { return c.driver }

type dsnConnector struct {
	dsn    string
	driver driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }
